package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	goingNewIssueTool       = "dispatch_issue"
	goingNewIssueNotFiled   = "NEW_ISSUE_NOT_FILED"
	goingNewIssueDuplicate  = "NEW_ISSUE_DUPLICATE"
	goingNewIssueSourceGone = "NEW_ISSUE_SOURCE_GONE"
	goingNewIssueCode       = "NEW_ISSUE_"
	goingNewIssueRepeat     = 30 * time.Second
	goingNewIssueOnce       = "a run of the File line plans one new issue, once, and nothing else"
	goingFilingKept         = "new_issue"
	goingFilingDone         = "new_issue_done"
	goingFiledSpec          = "spec"
	goingFiledRoute         = "route"
)

var goingNewIssueEndWords = map[string]string{
	goingNewIssueNotFiled:   "Dispatch did not create the issue",
	goingNewIssueDuplicate:  "Dispatch found an open issue like it in the project, so it created none",
	goingNewIssueSourceGone: "you can no longer read a record that the issue was written from, so Dispatch created none",
}

var goingNewIssueFields = []string{"title", "project", "parent", "priority", "labels"}

type goingFilingFailed struct{ code string }

func (e goingFilingFailed) Error() string { return e.code + ": " + goingNewIssueEndWords[e.code] }

func goingFilingEndReason(reason string) (string, bool) {
	if !strings.HasPrefix(reason, goingNewIssueCode) {
		return reason, true
	}
	if _, known := goingNewIssueEndWords[reason]; !known {
		return "", false
	}
	return goingFilingFailed{code: reason}.Error(), true
}

type goingKeptFiling struct {
	Spec    string   `json:"spec"`
	Sources []string `json:"sources"`
}

func goingFiledRun(run agentwire.ClaimedRun) bool { return run.Kind == agentwire.RunNewIssue }

func goingFiledPlan(ctx context.Context, q queryer, run string) (bool, error) {
	var kind string
	err := q.QueryRow(ctx, `select coalesce(kind, '') from going_runs where id = $1::uuid`, run).Scan(&kind)
	return kind == agentwire.RunNewIssue, err
}

func goingFilingProposal(ctx context.Context, q queryer, run string, step int, proposal agentwire.PlanProposal) error {
	once := goingplan.Refusal{Reason: goingNewIssueOnce}
	if len(proposal.Changes) != 1 || proposal.Changes[0].Tool != goingNewIssueTool || len(proposal.Changes[0].Needs) != 0 {
		return once
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(proposal.Changes[0].Arguments, &fields) != nil {
		return once
	}
	for field := range fields {
		if !slices.Contains(goingNewIssueFields, field) {
			return once
		}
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

func (w *changeWork) fileIssue(ctx context.Context, login string, plan *goingplan.Plan) (string, error) {
	if plan == nil {
		state, err := w.proposeFiling(ctx, login)
		if state != "" || err != nil {
			return state, err
		}
	} else if err := w.keptSourcesHeld(ctx); err != nil {
		return "", err
	}
	if err := w.carryFiling(ctx, login); err != nil {
		return "", err
	}
	return w.endFiling(ctx)
}

func (w *changeWork) keptSourcesHeld(ctx context.Context) error {
	pool := w.a.s.deps.Store.Pool
	if key, err := goingFiledIssue(ctx, pool, w.run.ID); err != nil || key != "" {
		return err
	}
	kept, err := goingKeptFilingOf(ctx, pool, w.run.ID)
	if err != nil {
		return err
	}
	gone, err := w.sourcesGone(ctx, kept.Sources)
	if err != nil {
		return err
	}
	if gone {
		return goingFilingFailed{code: goingNewIssueSourceGone}
	}
	return nil
}

func (w *changeWork) proposeFiling(ctx context.Context, login string) (string, error) {
	asked, err := w.asked(ctx, login)
	if err != nil {
		return "", err
	}
	outcome, filing, err := changeplan.File(ctx, w, asked)
	if err != nil {
		return "", err
	}
	if outcome.Proposal == nil {
		return agentwire.StateDone, w.reply(ctx, outcome.Question)
	}
	gone, err := w.sourcesGone(ctx, filing.Sources)
	if err != nil {
		return "", err
	}
	if gone {
		return "", goingFilingFailed{code: goingNewIssueSourceGone}
	}
	if err := w.keepFiling(ctx, filing); err != nil {
		return "", err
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
		w.step++
		return "", nil
	case refusal.Code == agentwire.CodeCallRefused:
		w.a.s.log().Warn("dispatch: a new issue was refused", "run", w.run.ID, "error", refusal)
		return "", goingFilingFailed{code: goingNewIssueNotFiled}
	default:
		return "", refusal
	}
}

func (w *changeWork) keepFiling(ctx context.Context, filing changeplan.Filing) error {
	body, err := json.Marshal(map[string]goingKeptFiling{goingFilingKept: {Spec: filing.Spec, Sources: filing.Sources}})
	if err != nil {
		return err
	}
	return w.keepStep(ctx, body, "Kept the spec of the new issue and the records it was written from")
}

func goingKeptFilingOf(ctx context.Context, q queryer, run string) (goingKeptFiling, error) {
	var kept goingKeptFiling
	var body []byte
	err := q.QueryRow(ctx, `select body->$2::text from going_run_steps where run_id = $1::uuid and body ? $2::text
		order by step desc limit 1`, run, goingFilingKept).Scan(&body)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return kept, nil
	case err != nil:
		return kept, err
	}
	return kept, json.Unmarshal(body, &kept)
}

func goingFilingNoted(ctx context.Context, q queryer, run, part string) (bool, error) {
	var noted bool
	err := q.QueryRow(ctx, `select exists(select from going_run_steps where run_id = $1::uuid and body->>$2::text = $3)`,
		run, goingFilingDone, part).Scan(&noted)
	return noted, err
}

func (w *changeWork) filingNote(ctx context.Context, part, label string) error {
	body, err := json.Marshal(map[string]string{goingFilingDone: part})
	if err != nil {
		return err
	}
	frame, err := json.Marshal(map[string]string{"label": label})
	if err != nil {
		return err
	}
	return w.keepStep(ctx, body, label, agentwire.Frame{Name: "call", Data: frame})
}

func (w *changeWork) sourcesGone(ctx context.Context, sources []string) (bool, error) {
	for _, source := range sources {
		path, query := "/api/v2/issues/"+url.PathEscape(source), url.Values(nil)
		if strings.HasPrefix(source, "dispatch://") {
			path, query = "/api/v2/references", url.Values{"to": {source}, "limit": {"1"}}
		}
		var read json.RawMessage
		found, err := w.read(ctx, path, query, &read)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil
		}
	}
	return false, nil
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

func (w *changeWork) endFiling(ctx context.Context) (string, error) {
	pool := w.a.s.deps.Store.Pool
	key, err := goingFiledIssue(ctx, pool, w.run.ID)
	if err != nil {
		return "", err
	}
	if key == "" {
		code, err := goingFilingRefusal(ctx, pool, w.run.ID)
		if err != nil {
			return "", err
		}
		return "", goingFilingFailed{code: code}
	}
	w.filed = key
	if err := w.specFiled(ctx, key); err != nil {
		return "", err
	}
	return agentwire.StateDone, w.routeFiled(ctx, key)
}

func goingFilingRefusal(ctx context.Context, q queryer, run string) (string, error) {
	landings, err := goingplan.Landings(ctx, q, run)
	if err != nil {
		return "", err
	}
	for _, landing := range landings {
		if landing.Effect == nil && goingAnswerCode(landing.Answer) == apicode.PossibleDuplicate.Name() {
			return goingNewIssueDuplicate, nil
		}
	}
	return goingNewIssueNotFiled, nil
}

func (w *changeWork) specFiled(ctx context.Context, key string) error {
	pool := w.a.s.deps.Store.Pool
	kept, err := goingKeptFilingOf(ctx, pool, w.run.ID)
	if err != nil || kept.Spec == "" {
		return err
	}
	if noted, err := goingFilingNoted(ctx, pool, w.run.ID, goingFiledSpec); err != nil || noted {
		return err
	}
	gone, err := w.sourcesGone(ctx, kept.Sources)
	if err != nil {
		return err
	}
	if gone {
		return w.filingNote(ctx, goingFiledSpec, "Left out: the spec of "+key+", which came from a record you can no longer read")
	}
	held, err := w.heldSpec(ctx, key)
	if err != nil {
		return err
	}
	switch {
	case held == "":
	case strings.Join(strings.Fields(held), " ") == strings.Join(strings.Fields(kept.Spec), " "):
		return w.filingNote(ctx, goingFiledSpec, "Wrote the spec of "+key)
	default:
		return w.filingNote(ctx, goingFiledSpec, "Left out: the spec of "+key+", which has a spec already")
	}
	body, err := json.Marshal(map[string]string{"name": "spec.md", "content": kept.Spec})
	if err != nil {
		return err
	}
	answer, err := w.filingWrite(ctx, goingplan.Call{Method: http.MethodPost, Path: "/api/v2/issues/" + key + "/artifacts", Body: body})
	if err != nil {
		return err
	}
	if refused := goingFilingRefused(answer); refused != "" {
		w.a.s.log().Warn("dispatch: a filed issue was given no spec", "run", w.run.ID, "issue", key, "status", answer.Status)
		return w.filingNote(ctx, goingFiledSpec, "Left out: the spec of "+key+", which Dispatch "+refused)
	}
	return w.filingNote(ctx, goingFiledSpec, "Wrote the spec of "+key)
}

func (w *changeWork) heldSpec(ctx context.Context, key string) (string, error) {
	var issue changeIssue
	found, err := w.read(ctx, "/api/v2/issues/"+url.PathEscape(key), nil, &issue)
	if err != nil || !found || issue.PrimaryArtifactID == "" {
		return "", err
	}
	var spec struct{ Markdown string }
	_, err = w.read(ctx, "/api/v2/artifacts/"+url.PathEscape(issue.PrimaryArtifactID), url.Values{"include": {"text"}}, &spec)
	return spec.Markdown, err
}

func (w *changeWork) filingWrite(ctx context.Context, call goingplan.Call) (agentwire.CallAnswer, error) {
	started := time.Now()
	for pause := changeRetryPause; ; pause = min(2*pause, changeLongestPause) {
		caller, err := w.filingCaller(ctx)
		if err != nil {
			return agentwire.CallAnswer{}, err
		}
		answer := w.a.s.serveGoingWrite(ctx, caller, call, nil)
		switch {
		case !goingFilingAgain(answer), w.lastTry:
			return answer, nil
		case time.Since(started) < w.a.rowTime:
			if err := pauseFor(ctx, pause); err != nil {
				return answer, err
			}
			continue
		}
		ends, err := goingrun.ReleaseUnfinishedEnds(ctx, w.a.s.deps.Store.Pool, w.run.ID)
		if err != nil {
			return answer, err
		}
		if !ends {
			return answer, fmt.Errorf("%w: %s %s answered %d", errRowsUnwritten, call.Method, call.Path, answer.Status)
		}
		w.lastTry = true
	}
}

func goingFilingAgain(answer agentwire.CallAnswer) bool {
	return answer.Cut || answer.Status >= http.StatusInternalServerError || answer.Status == http.StatusTooManyRequests ||
		goingPassingCodes[goingAnswerCode(answer)]
}

func goingFilingRefused(answer agentwire.CallAnswer) string {
	switch {
	case goingFilingAgain(answer):
		return "could not store"
	case answer.Status >= http.StatusMultipleChoices:
		return "refused"
	}
	return ""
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

func (w *changeWork) routeFiled(ctx context.Context, key string) error {
	set, err := w.a.s.configuredNewIssue(ctx)
	if err != nil || set.Session == "" {
		return err
	}
	if noted, err := goingFilingNoted(ctx, w.a.s.deps.Store.Pool, w.run.ID, goingFiledRoute); err != nil || noted {
		return err
	}
	body, err := json.Marshal(map[string]string{"route": "session:" + set.Session})
	if err != nil {
		return err
	}
	answer, err := w.filingWrite(ctx, goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/issues/" + key, Body: body})
	if err != nil {
		return err
	}
	if refused := goingFilingRefused(answer); refused != "" {
		w.a.s.log().Warn("dispatch: a filed issue was not routed", "run", w.run.ID, "issue", key, "status", answer.Status)
		return w.filingNote(ctx, goingFiledRoute, "Left out: the route of "+key+" to the session that takes new issues, which Dispatch "+refused)
	}
	return w.filingNote(ctx, goingFiledRoute, "Routed "+key+" to the session that takes new issues")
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
