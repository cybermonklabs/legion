package going

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	goingNewIssueRepeat = 30 * time.Second
)

const (
	goingNewIssuePath = "/api/v2/issues"
	goingFilingDone   = "new_issue_done"
	goingFiledRoute   = "route"
)

var goingNewIssueMembers = []string{"title", "project", "parent", "priority", "labels", "spec"}

func goingFilingRun(ctx context.Context, q core.Queryer, run string) (bool, error) {
	var kind string
	err := q.QueryRow(ctx, `select coalesce(kind, '') from going_runs where id = $1::uuid`, run).Scan(&kind)
	return kind == agentwire.RunNewIssue, err
}

func goingFiledPlan(ctx context.Context, q core.Queryer, run string, plan int) (bool, error) {
	var filed bool
	err := q.QueryRow(ctx, `select coalesce(bool_or((proposal->>'filed')::boolean), false) from going_plans
		where run_id = $1::uuid and plan = $2`, run, plan).Scan(&filed)
	return filed, err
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

func goingFiledAtOnce(ctx context.Context, q core.Queryer, run string, step int, proposal agentwire.PlanProposal) (bool, error) {
	if !proposal.Filed || len(proposal.Changes) != 1 {
		return false, nil
	}
	call, ok := goingFiledCall(proposal.Changes[0])
	if !ok {
		return false, nil
	}
	if _, labelled := call.Body["labels"]; labelled {
		return false, nil
	}
	var earlier bool
	if err := q.QueryRow(ctx, `select exists(select from going_plans where run_id = $1::uuid and step <> $2)`, run, step).Scan(&earlier); err != nil {
		return false, err
	}
	return !earlier, nil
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

func goingFilingNoted(ctx context.Context, q core.Queryer, run, part string) (bool, error) {
	var noted bool
	err := q.QueryRow(ctx, `select exists(select from going_run_steps where run_id = $1::uuid and body->>$2::text = $3)`,
		run, goingFilingDone, part).Scan(&noted)
	return noted, err
}

func (a *AgentListener) filingNote(ctx context.Context, request agentwire.CallRequest, part, label string) *apirefusal.AgentRefusal {
	frame, err := json.Marshal(map[string]string{"label": label})
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return a.filingStep(ctx, request, part, label, []agentwire.Frame{{Name: "call", Data: frame}})
}

func (a *AgentListener) filingStep(ctx context.Context, request agentwire.CallRequest, part, note string, frames []agentwire.Frame) *apirefusal.AgentRefusal {
	body, err := json.Marshal(map[string]string{goingFilingDone: part})
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	var taken int
	if err := a.S.Deps.Store.Pool.QueryRow(ctx, `select coalesce(max(step), 0) from (
		select step from going_run_steps where run_id = $1::uuid
		union all select step from going_plans where run_id = $1::uuid
		union all select step from going_plan_landings where run_id = $1::uuid) taken`, request.Run).Scan(&taken); err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	_, refusal := a.step(ctx, agentwire.StepRequest{Run: request.Run, LeaseToken: request.LeaseToken, Step: taken + 1,
		Kind: agentwire.StepModel, Body: body, Note: note, Frames: frames})
	return refusal
}

func (a *AgentListener) filedRouteWaits(ctx context.Context, q core.Queryer, run string, landing goingplan.Landing) (string, bool, error) {
	if landing.Effect == nil || landing.Effect.Kind != "create" || landing.Effect.Item == "" {
		return "", false, nil
	}
	filed, err := goingFiledPlan(ctx, q, run, landing.Plan)
	if err != nil || !filed {
		return "", false, err
	}
	set, err := a.S.ConfiguredNewIssue(ctx)
	if err != nil || set.Session == "" {
		return "", false, err
	}
	noted, err := goingFilingNoted(ctx, q, run, goingFiledRoute)
	if err != nil || noted {
		return "", false, err
	}
	return set.Session, true, nil
}

func (a *AgentListener) unroutedFiledRows(ctx context.Context, run string, plan *goingplan.Plan, rows []agentwire.PlanRun) ([]agentwire.PlanRun, error) {
	pool := a.S.Deps.Store.Pool
	filed, err := goingFiledPlan(ctx, pool, run, plan.Number)
	if err != nil || !filed {
		return rows, err
	}
	landings, err := goingplan.Landings(ctx, pool, run)
	if err != nil {
		return rows, err
	}
	for _, landing := range landings {
		if landing.Plan != plan.Number || landing.Row < 0 || landing.Row >= len(plan.Rows) {
			continue
		}
		_, waits, err := a.filedRouteWaits(ctx, pool, run, landing)
		if err != nil || !waits {
			return rows, err
		}
		row := plan.Rows[landing.Row]
		if slices.ContainsFunc(rows, func(pending agentwire.PlanRun) bool { return pending.Row == row.Number }) {
			return rows, nil
		}
		return append(rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number}, Tool: row.Tool, Arguments: row.Arguments, Tries: row.Tries}), nil
	}
	return rows, nil
}

func (a *AgentListener) routeFiled(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller, try goingTry, landing goingplan.Landing) *apirefusal.AgentRefusal {
	session, waits, err := a.filedRouteWaits(ctx, a.S.Deps.Store.Pool, request.Run, landing)
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if !waits {
		return nil
	}
	key := landing.Effect.Item
	body, err := json.Marshal(map[string]string{"route": "session:" + session})
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	answer, code, _ := Of(a.S).sendGoingWrite(ctx, caller, goingplan.Call{Method: http.MethodPatch, Path: goingNewIssuePath + "/" + key, Body: body}, nil, Of(a.S).goingGrantAtCommit(request.Run, request.LeaseToken))
	passes := answer.Cut || answer.Status >= http.StatusInternalServerError || answer.Status == http.StatusTooManyRequests || goingPassingCodes[code]
	switch {
	case answer.Status >= 200 && answer.Status < 300:
		return a.filingStep(ctx, request, goingFiledRoute, "Routed "+key+" to the session that takes new issues", nil)
	case passes && !try.final:
		return apirefusal.AgentError(apicode.AgentCallFailed, goingRouteWords(answer), code.Name())
	case passes:
		a.S.Log().Warn("dispatch: a filed issue was not routed", "run", request.Run, "issue", key, "status", answer.Status)
		return a.filingNote(ctx, request, goingFiledRoute, "Left out: the route of "+key+" to the session that takes new issues, which Dispatch could not store")
	}
	a.S.Log().Warn("dispatch: a filed issue was not routed", "run", request.Run, "issue", key, "status", answer.Status)
	return a.filingNote(ctx, request, goingFiledRoute, "Left out: the route of "+key+" to the session that takes new issues, which Dispatch refused")
}
