package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	goingNewIssueTool     = "dispatch_issue"
	goingNewIssueNotFiled = "NEW_ISSUE_NOT_FILED"
	goingNewIssueUnfiled  = "the run proposed no issue to file"
	goingNewIssueRepeat   = 30 * time.Second
)

type goingFilingFailed struct{ why string }

func (e goingFilingFailed) Error() string { return goingNewIssueNotFiled + ": " + e.why }

func goingFiledRun(run agentwire.ClaimedRun) bool { return run.Kind == agentwire.RunNewIssue }

func goingFiledPlan(ctx context.Context, q queryer, run string) (bool, error) {
	var kind string
	err := q.QueryRow(ctx, `select coalesce(kind, '') from going_runs where id = $1::uuid`, run).Scan(&kind)
	return kind == agentwire.RunNewIssue, err
}

func (w *changeWork) fileIssue(ctx context.Context, login string, plan *goingplan.Plan) (string, error) {
	if plan == nil {
		state, err := w.proposeFiling(ctx, login)
		if state != "" || err != nil {
			return state, err
		}
	}
	if err := w.carryFiling(ctx, login); err != nil {
		return "", err
	}
	return w.endFiling(ctx, login)
}

func (w *changeWork) proposeFiling(ctx context.Context, login string) (string, error) {
	asked, err := w.asked(ctx, login)
	if err != nil {
		return "", err
	}
	outcome, spec, err := changeplan.File(ctx, w, asked)
	if err != nil {
		return "", err
	}
	if outcome.Proposal == nil {
		return agentwire.StateDone, w.reply(ctx, outcome.Question)
	}
	set, err := w.a.s.configuredNewIssue(ctx)
	if err != nil {
		return "", err
	}
	goingNewIssueLabel(outcome.Proposal, set.Label)
	request := w.request(agentwire.KindPlan)
	request.Proposal = outcome.Proposal
	_, refusal := w.retried(ctx, request)
	switch {
	case refusal == nil:
		w.spec = spec
		w.step++
		return "", nil
	case refusal.Code == agentwire.CodeCallRefused:
		w.a.s.log().Warn("dispatch: a new issue was refused", "run", w.run.ID, "error", refusal)
		return "", goingFilingFailed{why: goingNewIssueUnfiled}
	default:
		return "", refusal
	}
}

func goingNewIssueLabel(proposal *agentwire.PlanProposal, label string) {
	if label == "" || len(proposal.Changes) != 1 || proposal.Changes[0].Tool != goingNewIssueTool {
		return
	}
	var arguments map[string]any
	if json.Unmarshal(proposal.Changes[0].Arguments, &arguments) != nil {
		return
	}
	written, held := arguments["labels"].([]any)
	if _, named := arguments["labels"]; named && !held {
		return
	}
	if slices.Contains(written, any(label)) {
		return
	}
	arguments["labels"] = append(written, label)
	raw, err := json.Marshal(arguments)
	if err != nil {
		return
	}
	proposal.Changes[0].Arguments = raw
}

func (w *changeWork) carryFiling(ctx context.Context, login string) error {
	caller, err := w.filingCaller(ctx)
	if err != nil {
		return err
	}
	rows, err := w.a.pendingGoingRows(ctx, caller, w.run.ID)
	if err != nil || len(rows) == 0 {
		return err
	}
	w.run.Rows = rows
	_, err = w.carryOut(ctx)
	return err
}

func (w *changeWork) filingCaller(ctx context.Context) (resolvedCaller, error) {
	lease, err := goingrun.ReadLease(ctx, w.a.s.deps.Store.Pool, w.run.ID, w.run.LeaseToken)
	if err != nil {
		return resolvedCaller{}, err
	}
	return w.a.s.goingGrantCaller(ctx, w.run.ID, lease.BudgetEnds)
}

func (w *changeWork) endFiling(ctx context.Context, login string) (string, error) {
	key, err := goingFiledIssue(ctx, w.a.s.deps.Store.Pool, w.run.ID)
	if err != nil {
		return "", err
	}
	if key == "" {
		why, err := w.filingRefusal(ctx, login)
		if err != nil {
			return "", err
		}
		return "", goingFilingFailed{why: why}
	}
	w.filed = key
	if err := w.specFiled(ctx, key); err != nil {
		return "", err
	}
	return agentwire.StateDone, w.routeFiled(ctx, key)
}

func (w *changeWork) specFiled(ctx context.Context, key string) error {
	if w.spec == "" {
		return nil
	}
	caller, err := w.filingCaller(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"name": "spec.md", "content": w.spec})
	if err != nil {
		return err
	}
	answer := w.a.s.serveGoingWrite(ctx, caller, goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + key + "/artifacts", Body: body}, nil)
	if answer.Status >= http.StatusMultipleChoices || answer.Cut {
		w.a.s.log().Warn("dispatch: a filed issue was given no spec", "run", w.run.ID, "issue", key, "status", answer.Status)
		return w.Note(ctx, "Left out: the spec of "+key+", which Dispatch refused")
	}
	return w.Note(ctx, "Wrote the spec of "+key)
}

func goingFiledIssue(ctx context.Context, q queryer, run string) (string, error) {
	landings, err := goingplan.Landings(ctx, q, run)
	if err != nil {
		return "", err
	}
	for _, landing := range landings {
		if landing.Effect != nil && landing.Effect.Kind == "create" {
			return landing.Effect.Item, nil
		}
	}
	return "", nil
}

func (w *changeWork) filingRefusal(ctx context.Context, login string) (string, error) {
	pool := w.a.s.deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, w.run.ID, login)
	if err != nil || plan == nil {
		return goingNewIssueUnfiled, err
	}
	reader, err := w.a.s.goingPlanReader(ctx, pool, model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true})
	if err != nil {
		return "", err
	}
	if err := reader.tell(ctx, plan); err != nil {
		return "", err
	}
	for _, row := range plan.Rows {
		if row.Tool == goingNewIssueTool && row.Reason != "" {
			return "the issue was not filed: " + row.Reason, nil
		}
	}
	return goingNewIssueUnfiled, nil
}

func (w *changeWork) routeFiled(ctx context.Context, key string) error {
	set, err := w.a.s.configuredNewIssue(ctx)
	if err != nil || set.Session == "" {
		return err
	}
	caller, err := w.filingCaller(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"route": "session:" + set.Session})
	if err != nil {
		return err
	}
	answer := w.a.s.serveGoingWrite(ctx, caller, goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/issues/" + key, Body: body}, nil)
	if answer.Status >= http.StatusMultipleChoices || answer.Cut {
		w.a.s.log().Warn("dispatch: a filed issue was not routed", "run", w.run.ID, "issue", key, "status", answer.Status)
		return w.Note(ctx, "Left out: the route of "+key+" to the session that takes new issues, which Dispatch refused")
	}
	return w.Note(ctx, "Routed "+key+" to the session that takes new issues")
}

func (a *AgentListener) approveFiledPlan(ctx context.Context, tx pgx.Tx, run, login string, plan goingplan.Plan, backend *planBackend) (*goingplan.Plan, error) {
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
