package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	goingNewIssuePath = "/api/v2/issues"
	goingNewIssueOnce = "a run of the File line plans one new issue, once, and nothing else"
	goingFilingDone   = "new_issue_done"
	goingFiledRoute   = "route"
)

var goingNewIssueMembers = []string{"title", "project", "parent", "priority", "labels", "spec"}

func goingFiledPlan(ctx context.Context, q Queryer, run string) (bool, error) {
	var kind string
	err := q.QueryRow(ctx, `select coalesce(kind, '') from going_runs where id = $1::uuid`, run).Scan(&kind)
	return kind == agentwire.RunNewIssue, err
}

func goingFiledCall(change agentwire.PlanChange) (goingapi.Call, bool) {
	if change.Tool != agentwire.ToolDispatch || len(change.Needs) != 0 {
		return goingapi.Call{}, false
	}
	call, err := goingapi.ParseCall(change.Arguments)
	if err != nil || call.Method != http.MethodPost || call.Path != goingNewIssuePath || len(call.Query) != 0 {
		return goingapi.Call{}, false
	}
	for member := range call.Body {
		if !slices.Contains(goingNewIssueMembers, member) {
			return goingapi.Call{}, false
		}
	}
	return call, true
}

func goingFilingProposal(ctx context.Context, q Queryer, run string, step int, proposal agentwire.PlanProposal) error {
	once := goingplan.Refusal{Reason: goingNewIssueOnce}
	if len(proposal.Changes) != 1 {
		return once
	}
	if _, ok := goingFiledCall(proposal.Changes[0]); !ok {
		return once
	}
	var earlier bool
	if err := q.QueryRow(ctx, `select exists(select from going_plans where run_id = $1::uuid and step <> $2)`, run, step).Scan(&earlier); err != nil {
		return err
	}
	if earlier {
		return once
	}
	return nil
}

func goingNewIssueLabel(proposal agentwire.PlanProposal, label string) (agentwire.PlanProposal, error) {
	if label == "" || len(proposal.Changes) != 1 {
		return proposal, nil
	}
	call, ok := goingFiledCall(proposal.Changes[0])
	if !ok {
		return proposal, nil
	}
	written, _ := call.Body["labels"].([]any)
	if slices.Contains(written, any(label)) {
		return proposal, nil
	}
	call.Body["labels"] = append(written, label)
	raw, err := call.Raw()
	if err != nil {
		return proposal, err
	}
	labelled := proposal
	labelled.Changes = []agentwire.PlanChange{proposal.Changes[0]}
	labelled.Changes[0].Arguments = raw
	return labelled, nil
}

func (a *AgentListener) approveFiledPlan(ctx context.Context, tx pgx.Tx, run string, plan goingplan.Plan, backend *PlanBackend) (*goingplan.Plan, error) {
	yes := true
	ticks := make([]goingplan.Tick, 0, len(plan.Rows))
	for _, row := range plan.Rows {
		ticks = append(ticks, goingplan.Tick{Row: row.Number, Tick: &yes})
	}
	next, refreshed, err := goingplan.Review(ctx, plan, ticks, backend)
	if err != nil {
		return nil, err
	}
	if refreshed {
		return nil, fmt.Errorf("the new issue of run %s changed while it was filed", run)
	}
	if err := goingplan.UpdateReview(ctx, tx, next); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `update going_plans set approver_kind = g.kind,
		approver_generation = g.generation, approver_expires_at = g.expires_at
		from going_run_grants g where going_plans.run_id = $1::uuid and going_plans.plan = $2
		and g.run_id = going_plans.run_id`, run, next.Number); err != nil {
		return nil, err
	}
	if err := goingrun.RecordPlanReview(ctx, tx, run, next.Number, "approve"); err != nil {
		return nil, err
	}
	return &next, nil
}

func goingFilingNoted(ctx context.Context, q Queryer, run, part string) (bool, error) {
	var noted bool
	err := q.QueryRow(ctx, `select exists(select from going_run_steps where run_id = $1::uuid and body->>$2::text = $3)`,
		run, goingFilingDone, part).Scan(&noted)
	return noted, err
}

func (a *AgentListener) filingNote(ctx context.Context, request agentwire.CallRequest, part, label string) *agentwire.Error {
	body, err := json.Marshal(map[string]string{goingFilingDone: part})
	if err != nil {
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	frame, err := json.Marshal(map[string]string{"label": label})
	if err != nil {
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	var taken int
	if err := a.S.Deps.Store.Pool.QueryRow(ctx, `select coalesce(max(step), 0) from (
		select step from going_run_steps where run_id = $1::uuid
		union all select step from going_plans where run_id = $1::uuid
		union all select step from going_plan_landings where run_id = $1::uuid) taken`, request.Run).Scan(&taken); err != nil {
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	_, refusal := a.step(ctx, agentwire.StepRequest{Run: request.Run, LeaseToken: request.LeaseToken, Step: taken + 1,
		Kind: agentwire.StepModel, Body: body, Note: label, Frames: []agentwire.Frame{{Name: "call", Data: frame}}})
	return refusal
}

// routeFiled routes the issue a File line run created to the session that takes new issues, once
// its create landed. A failure that may pass goes back to the agent while it has tries left, so
// that the row's next try routes it; on the last try the run notes that the route was left out.
func (a *AgentListener) routeFiled(ctx context.Context, request agentwire.CallRequest, caller ResolvedCaller, try goingTry, landing goingplan.Landing) *agentwire.Error {
	if landing.Effect == nil || landing.Effect.Kind != "create" || landing.Effect.Item == "" {
		return nil
	}
	pool := a.S.Deps.Store.Pool
	filed, err := goingFiledPlan(ctx, pool, request.Run)
	if err != nil {
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if !filed {
		return nil
	}
	set, err := a.S.ConfiguredNewIssue(ctx)
	if err != nil {
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if set.Session == "" {
		return nil
	}
	if noted, err := goingFilingNoted(ctx, pool, request.Run, goingFiledRoute); err != nil || noted {
		if err != nil {
			return goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return nil
	}
	key := landing.Effect.Item
	body, err := json.Marshal(map[string]string{"route": "session:" + set.Session})
	if err != nil {
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	answer, _ := a.S.ServeGoingWrite(ctx, caller, goingplan.Call{Method: http.MethodPatch, Path: goingNewIssuePath + "/" + key, Body: body}, nil)
	code := GoingAnswerCode(answer)
	passes := answer.Cut || answer.Status >= http.StatusInternalServerError || answer.Status == http.StatusTooManyRequests || GoingPassingCodes[code]
	switch {
	case answer.Status >= 200 && answer.Status < 300:
		return a.filingNote(ctx, request, goingFiledRoute, "Routed "+key+" to the session that takes new issues")
	case passes && !try.final:
		return &agentwire.Error{Code: agentwire.CodeCallFailed, Message: GoingAnswerMessage(answer), Reason: code}
	case passes:
		a.S.Log().Warn("dispatch: a filed issue was not routed", "run", request.Run, "issue", key, "status", answer.Status)
		return a.filingNote(ctx, request, goingFiledRoute, "Left out: the route of "+key+" to the session that takes new issues, which Dispatch could not store")
	}
	a.S.Log().Warn("dispatch: a filed issue was not routed", "run", request.Run, "issue", key, "status", answer.Status)
	return a.filingNote(ctx, request, goingFiledRoute, "Left out: the route of "+key+" to the session that takes new issues, which Dispatch refused")
}
