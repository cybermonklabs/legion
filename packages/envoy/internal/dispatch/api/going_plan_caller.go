package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) serializeGoingWrites(ctx context.Context, id string) (pgx.Tx, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := lockGoingWrites(ctx, tx, id); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func lockGoingWrites(ctx context.Context, tx pgx.Tx, id string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, id)
}

var goingWriteTools, goingWriteRoutes = func() (map[string]bool, map[[2]string]bool) {
	tools, routes := make(map[string]bool), make(map[[2]string]bool)
	for _, tool := range goingtools.Writes() {
		tools[tool.Spec.Name] = true
		for _, route := range tool.Routes {
			routes[[2]string{route.Method, route.Pattern}] = true
			for _, undo := range route.UndoRoutes {
				method, pattern, _ := strings.Cut(undo, " ")
				routes[[2]string{method, pattern}] = true
			}
		}
	}
	return tools, routes
}()

func goingWriteTool(name string) bool { return goingWriteTools[name] }

func (a *AgentListener) pendingGoingRows(ctx context.Context, caller resolvedCaller, run string) ([]agentwire.PlanRun, bool, error) {
	pool := a.s.deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, run, model.CanonicalLogin(caller.actor.ID))
	if err != nil || plan == nil || plan.State != "approved" {
		return nil, plan != nil, err
	}
	if err := a.s.renewGoingApproval(ctx, run, plan.Number, caller.actor.ID, nil); err != nil {
		return nil, true, err
	}
	reader, err := a.s.goingPlanReader(ctx, pool, caller.actor)
	if err != nil {
		return nil, true, err
	}
	var rows []agentwire.PlanRun
	for _, row := range plan.Rows {
		if row.State != "approved" {
			continue
		}
		if err := goingplan.CheckVisibility(ctx, reader.lookups, row); err != nil {
			return nil, true, err
		}
		rows = append(rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number}, Tool: row.Tool, Arguments: row.Arguments})
	}
	return rows, true, nil
}

func (a *AgentListener) callApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	denied := func(reason string) (agentwire.CallAnswer, *agentwire.Error) {
		return none, goingAgentRefusal(agentwire.CodeWriteNotApproved, "%s", reason)
	}
	if request.Row == nil || request.Step < 1 || request.Call < 1 {
		return denied("a write needs an approved row and a positive call key")
	}
	if err := a.s.renewGoingApproval(ctx, request.Run, request.Row.Plan, admitted.actor.ID, &request.Row.Row); err != nil {
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable):
			return none, goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case goingApprovalDenied(err):
			return denied("the reviewer's sign-in is no longer current")
		default:
			return none, goingAgentRefusal(agentwire.CodeCallFailed, "the server could not check the approved row")
		}
	}
	guard, err := a.s.serializeGoingWrites(ctx, request.Run)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer guard.Rollback(ctx)
	caller, refused := a.authorizeCallOn(ctx, guard, request, false)
	if refused != nil {
		return none, refused
	}
	plan, err := goingplan.PlanOf(ctx, guard, request.Run, model.CanonicalLogin(caller.actor.ID))
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if plan == nil || plan.Number != request.Row.Plan || request.Row.Row < 0 || request.Row.Row >= len(plan.Rows) {
		return denied("the call does not name a row of the run's current plan")
	}
	row := plan.Rows[request.Row.Row]
	if row.Tool != request.Tool || !goingplan.SameValue(row.Arguments, request.Arguments) {
		return denied("the tool and arguments must match the approved row")
	}
	backend, err := a.s.goingPlanBackend(ctx, guard, caller.actor)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if err := goingplan.CheckVisibility(ctx, backend.lookups, row); err != nil {
		return denied("the row's target is no longer available")
	}
	if err := checkReleasedWorkerSources(ctx, guard, caller, request.Run, "", false); err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	landings, err := goingplan.Landings(ctx, guard, request.Run)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	created := make(map[int]string)
	for _, l := range landings {
		sameRow := l.Plan == plan.Number && l.Row == row.Number
		sameKey := l.Step == request.Step && l.Call == request.Call
		if sameRow && sameKey {
			if l.Effect != nil && l.Effect.Kind == "create" {
				if _, err := backend.issue(ctx, l.Effect.Item); err != nil {
					return denied("the created issue is no longer available")
				}
			}
			if l.Answer.Status == http.StatusFailedDependency {
				return none, goingAgentRefusal(agentwire.CodeRowSkipped, "a required change did not land")
			}
			return l.Answer, nil
		}
		if sameRow || sameKey {
			return denied("the row or the call key has already run")
		}
		if l.Plan == plan.Number && l.Effect != nil && l.Effect.Kind == "create" {
			created[l.Row] = l.Effect.Item
		}
	}
	if plan.State != "approved" || row.State != "approved" {
		return denied("this row is not approved for execution")
	}
	if err := a.s.confirmGoingApproval(ctx, guard, request.Run, plan.Number, caller.actor.ID); err != nil {
		return denied("the reviewer's sign-in is no longer current")
	}
	for _, earlier := range plan.Rows[:row.Number] {
		if earlier.State == "approved" {
			return denied("approved rows run in their presented order")
		}
	}
	landing := goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call}
	skip := func(why string) (agentwire.CallAnswer, *agentwire.Error) {
		landing.Answer = agentwire.CallAnswer{Status: http.StatusFailedDependency, Body: goingRowRefusal(agentwire.CodeRowSkipped, why)}
		if err := a.finishGoingCall(ctx, request, landing, "skipped"); err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, goingAgentRefusal(agentwire.CodeRowSkipped, "%s", why)
	}
	for _, need := range row.Needs {
		switch plan.Rows[need].State {
		case "failed", "skipped":
			return skip(fmt.Sprintf("required row %d did not land", need))
		case "done":
		default:
			return denied("a required earlier row has not run")
		}
	}
	resolved, err := goingplan.ResolveCreates(row, created)
	if err != nil {
		return skip(err.Error())
	}
	before, err := backend.Observe(ctx, row.Change())
	if err != nil {
		var refused goingplan.Refusal
		if row.Class == goingtools.DocumentEdit && errors.As(err, &refused) {
			return denied(refused.Error())
		}
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	matches, err := backend.matchesGoingReview(ctx, *plan, row, before)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if !matches {
		return none, a.refreshGoingRow(ctx, request, *plan, row.Number)
	}
	if row.Automatic {
		ok, err := a.s.canAutoReview(ctx, guard, caller.actor, resolved)
		if err != nil || !ok {
			return none, a.refreshGoingRow(ctx, request, *plan, row.Number)
		}
	}
	if err := backend.Authorize(ctx, resolved.Change(), plan.Rows[:row.Number]); err != nil {
		return denied("the run's person can no longer make this change")
	}
	calls, err := goingplan.Translate(ctx, backend.lookups, resolved)
	if err != nil || len(calls) != 1 {
		return denied("the approved row no longer translates to one route")
	}
	mutation := &goingRouteMutation{item: row.Item, fields: row.Fields, session: backend.lookups.SessionID, automatic: row.Automatic}
	var publication *goingrun.Publication
	abortWrite := func(ctx context.Context, err error) error {
		if publication == nil {
			return err
		}
		var refusal *agentwire.Error
		if errors.As(err, &refusal) && refusal.Code == agentwire.CodeStaleLease {
			err = pgx.ErrNoRows
		}
		return publication.Abort(ctx, markDeniedWorkerPublication(err))
	}
	mutation.beginPublication = func(ctx context.Context, tx pgx.Tx) (pgx.Tx, error) {
		var err error
		publication, err = goingrun.BeginLeasedWrite(a.workerReleaseContext(ctx, request.Run), tx, request.Run, request.LeaseToken, func(ctx context.Context, tx pgx.Tx) error {
			if err := a.s.confirmGoingApproval(ctx, tx, request.Run, plan.Number, caller.actor.ID); err != nil {
				return err
			}
			if err := confirmReleasedWorkerSources(ctx, tx, caller, request.Run); err != nil {
				return markDeniedWorkerPublication(err)
			}
			return goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken)
		})
		if err != nil {
			return nil, err
		}
		if _, refusal := a.authorizeCallOn(ctx, publication, request, true); refusal != nil {
			return nil, abortWrite(ctx, refusal)
		}
		return publication, nil
	}
	mutation.beforeIssue = func(ctx context.Context, tx pgx.Tx) error {
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return abortWrite(ctx, err)
		}
		if _, refusal := a.authorizeCallOn(ctx, tx, request, true); refusal != nil {
			return abortWrite(ctx, refusal)
		}
		return nil
	}
	if row.Class == goingtools.Link {
		var shown struct{ Following bool }
		if err := json.Unmarshal(before.Before, &shown); err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		mutation.following = &shown.Following
	} else if row.Class == goingtools.DocumentEdit {
		var base goingDocumentBase
		if err := json.Unmarshal(row.Before, &base); err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if base.Token == "" || base.Version <= 0 {
			return denied("the approved row has no guarded document version")
		}
		mutation.document = &base
		mutation.documentIssue = row.Issue
	} else if row.Issue != "" {
		issue, err := backend.issue(ctx, row.Item)
		if err != nil {
			return denied("the issue is no longer available")
		}
		mutation.sequence = &issue.LastSeq
	}
	mutation.keep = func(ctx context.Context, tx pgx.Tx, effect *goingplan.Effect, status int) error {
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return abortWrite(ctx, err)
		}
		current, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return abortWrite(ctx, refused)
		}
		if err := confirmReleasedWorkerSources(ctx, tx, current, request.Run); err != nil {
			return abortWrite(ctx, err)
		}
		if err := a.s.confirmGoingApproval(ctx, tx, request.Run, plan.Number, current.actor.ID); err != nil {
			return err
		}
		if row.Automatic {
			ok, err := a.s.canAutoReview(ctx, tx, current.actor, resolved)
			if err != nil {
				return err
			}
			if !ok {
				return errIssueChanged()
			}
		}
		reader, err := a.s.goingPlanReader(ctx, tx, current.actor)
		if err != nil {
			return err
		}
		if err := goingplan.CheckVisibility(ctx, reader.lookups, row); err != nil {
			return err
		}
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return abortWrite(ctx, err)
		}
		landing.Answer = goingLandedAnswer(status, effect)
		if mutation.answerBody != nil {
			landing.Answer.Body = mutation.answerBody
		}
		landing.Effect = effect
		return goingplan.KeepLanding(ctx, tx, request.Run, landing, "done")
	}
	answer := a.s.serveGoingWrite(ctx, caller, calls[0], mutation)
	if publication != nil && publication.Err() != nil {
		err := publication.Err()
		var refused *agentwire.Error
		if errors.As(err, &refused) {
			return none, refused
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return none, goingStaleLease(request.Run)
		}
	}
	landings, err = goingplan.Landings(ctx, guard, request.Run)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	for _, l := range landings {
		if l.Plan == landing.Plan && l.Row == landing.Row {
			return l.Answer, nil
		}
	}
	code := goingAnswerCode(answer)
	documentConflict := row.Class == goingtools.DocumentEdit &&
		(code == apicode.PreconditionFailed.Name() || code == apicode.EditLostToConcurrentChange.Name())
	if answer.Status == http.StatusConflict && (code == apicode.IssueChanged.Name() || documentConflict) {
		reader, err := a.s.goingPlanBackend(ctx, guard, caller.actor)
		if err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		fresh, err := reader.Observe(ctx, row.Change())
		var refused goingplan.Refusal
		switch {
		case err == nil && (!documentConflict || !goingplan.SameBefore(row.Observation, fresh)):
			return none, a.refreshGoingRow(ctx, request, *plan, row.Number)
		case err != nil && (!documentConflict || !errors.As(err, &refused)):
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	if answer.Status < 400 || answer.Status >= 500 || answer.Cut {
		return none, goingAgentRefusal(agentwire.CodeCallFailed, "the canonical route did not record the row's outcome")
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: goingRowRefusal(code, "the write route refused the approved change"), ContentType: "application/json"}
	if err := a.finishGoingCall(ctx, request, landing, "failed"); err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return landing.Answer, nil
}

func (b *planBackend) matchesGoingReview(ctx context.Context, plan goingplan.Plan, row goingplan.Row, current goingplan.Observation) (bool, error) {
	if goingplan.SameBefore(row.Observation, current) {
		return true, nil
	}
	if !goingPlanRelationshipRow(row) {
		return false, nil
	}
	var sequence *int
	if err := b.q.QueryRow(ctx, `select (shown->>'reviewed_issue_sequence')::integer
		from going_plan_rows where run_id=$1::uuid and plan=$2 and row=$3`,
		plan.Run, plan.Number, row.Number).Scan(&sequence); err != nil {
		return false, err
	}
	if sequence == nil {
		return false, nil
	}
	issue, err := b.issue(ctx, row.Issue)
	if err != nil || issue.LastSeq != *sequence {
		return false, err
	}
	var reviewed struct {
		Parent       string   `json:"parent"`
		PriorityFrom string   `json:"priority_from"`
		Blockers     []string `json:"blocked_by"`
	}
	if err := json.Unmarshal(row.Before, &reviewed); err != nil {
		return false, err
	}
	visible := make(map[string]bool, len(reviewed.Blockers)+2)
	for _, key := range reviewed.Blockers {
		visible[key] = true
	}
	visible[reviewed.Parent], visible[reviewed.PriorityFrom] = true, true
	current.After = json.RawMessage("null")
	if err := filterGoingPlanRelationships(ctx, &current, func(context.Context, []string) (map[string]bool, error) {
		return visible, nil
	}); err != nil {
		return false, err
	}
	return goingplan.SameBefore(row.Observation, current), nil
}

func goingAnswerCode(answer agentwire.CallAnswer) string {
	var errorBody struct{ Code string }
	_ = json.Unmarshal(answer.Body, &errorBody)
	return errorBody.Code
}

func goingLandedAnswer(status int, effect *goingplan.Effect) agentwire.CallAnswer {
	answer := agentwire.CallAnswer{Status: status, ContentType: "application/json"}
	if status != http.StatusNoContent {
		body := map[string]string{}
		if effect != nil && effect.Kind == "create" {
			body["key"] = effect.Item
		}
		answer.Body, _ = json.Marshal(body)
	}
	return answer
}

func (a *AgentListener) finishGoingCall(ctx context.Context, req agentwire.CallRequest, landing goingplan.Landing, state string) error {
	return goingrun.WithLeasedPublication(a.workerReleaseContext(ctx, req.Run), a.s.deps.Store.Pool, req.Run, req.LeaseToken, func(tx pgx.Tx) error {
		current, refusal := a.authorizeCallOn(ctx, tx, req, true)
		if refusal != nil {
			return markDeniedWorkerPublication(refusal)
		}
		if err := confirmReleasedWorkerSources(ctx, tx, current, req.Run); err != nil {
			return markDeniedWorkerPublication(err)
		}
		if err := a.s.confirmGoingApproval(ctx, tx, req.Run, landing.Plan, current.actor.ID); err != nil {
			return err
		}
		if err := goingplan.KeepLanding(ctx, tx, req.Run, landing, state); err != nil {
			return err
		}
		if err := a.s.confirmGoingApproval(ctx, tx, req.Run, landing.Plan, current.actor.ID); err != nil {
			return err
		}
		return goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken)
	})
}

func (a *AgentListener) refreshGoingRow(ctx context.Context, req agentwire.CallRequest, plan goingplan.Plan, index int) *agentwire.Error {
	err := goingrun.WithLeasedPublication(a.workerReleaseContext(ctx, req.Run), a.s.deps.Store.Pool, req.Run, req.LeaseToken, func(tx pgx.Tx) error {
		current, refusal := a.authorizeCallOn(ctx, tx, req, true)
		if refusal != nil {
			return markDeniedWorkerPublication(refusal)
		}
		reader, err := a.s.goingPlanReader(ctx, tx, current.actor)
		if err != nil {
			return err
		}
		row := plan.Rows[index]
		if err := goingplan.CheckVisibility(ctx, reader.lookups, row); err != nil {
			return goingAgentRefusal(agentwire.CodeWriteNotApproved, "the row's target is no longer available")
		}
		before, err := reader.Observe(ctx, row.Change())
		var refused goingplan.Refusal
		if errors.As(err, &refused) {
			return goingAgentRefusal(agentwire.CodeWriteNotApproved, "the row's target is no longer available")
		}
		if err != nil {
			return err
		}
		projected := row
		projected.Observation = before
		paths, err := goingPlanSources(&goingplan.Plan{Rows: []goingplan.Row{projected}})
		if err != nil {
			return err
		}
		if err := checkWorkerSourcePaths(ctx, tx, current, agentwire.KindPlan, paths); err != nil {
			var denied *agentwire.Error
			if errors.As(err, &denied) && denied.Code == agentwire.CodeCallRefused {
				return goingAgentRefusal(agentwire.CodeWriteNotApproved, "the row's target is no longer available")
			}
			return err
		}
		if err := confirmReleasedWorkerSources(ctx, tx, current, req.Run); err != nil {
			return markDeniedWorkerPublication(err)
		}
		plan.State = "waiting"
		plan.Rows[index].State, plan.Rows[index].Observation = "waiting", before
		for i := range plan.Rows {
			if plan.Rows[i].Automatic && plan.Rows[i].State == "approved" {
				plan.Rows[i].State = "waiting"
			}
		}
		plan.Version, err = goingplan.Version(plan)
		if err != nil {
			return err
		}
		if err := goingplan.UpdateReview(ctx, tx, plan); err != nil {
			return err
		}
		if err := goingrun.PlanFrame(ctx, tx, req.Run, plan.Number, plan.State); err != nil {
			return err
		}
		if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil {
			return markDeniedWorkerPublication(refusal)
		}
		return goingrun.ResumePlan(ctx, tx, req.Run, "waiting")
	})
	if err != nil {
		return goingWorkerError(agentwire.CallCall, req.Run, err)
	}
	return goingAgentRefusal(agentwire.CodeRowWaits, "the target changed after approval; review the updated plan")
}

func (s *server) confirmGoingApproval(ctx context.Context, q queryer, run string, plan int, login string) error {
	approval, err := readGoingApproval(ctx, q, run, plan, login, nil)
	if err != nil {
		return err
	}
	return s.confirmGoingSignInOn(ctx, q, approval)
}

func goingApprovalDenied(err error) bool {
	var ended goingGrantEnded
	var refused goingplan.Refusal
	return errors.As(err, &ended) || errors.As(err, &refused) ||
		errors.Is(err, errGoingMutation) || errors.Is(err, pgx.ErrNoRows)
}

func (s *server) renewGoingApproval(ctx context.Context, run string, plan int, login string, row *int) error {
	pool := s.deps.Store.Pool
	approval, err := readGoingApproval(ctx, pool, run, plan, login, row)
	if row != nil && errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || approval.kind != goingGrantSignIn {
		return err
	}
	return s.goingSignInStands(ctx, pool, approval, true, refreshGoingMembership)
}

func readGoingApproval(ctx context.Context, q queryer, run string, plan int, login string, pendingRow *int) (goingGrant, error) {
	approval := goingGrant{login: model.CanonicalLogin(login)}
	var kind *string
	err := q.QueryRow(ctx, `select p.approver_kind, p.approver_generation, p.approver_expires_at
		from going_plans p where p.run_id = $1::uuid and p.plan = $2
		and ($3::int is null or (p.state = 'approved' and exists (
			select 1 from going_plan_rows r where r.run_id = p.run_id and r.plan = p.plan
			and r.row = $3 and r.state = 'approved'
		)))`, run, plan, pendingRow).Scan(&kind, &approval.generation, &approval.expires)
	if err != nil {
		return goingGrant{}, err
	}
	if kind == nil {
		return goingGrant{}, errGoingMutation
	}
	approval.kind = *kind
	return approval, nil
}

func (s *server) serveGoingWrite(ctx context.Context, caller resolvedCaller, call goingplan.Call, mutation *goingRouteMutation) agentwire.CallAnswer {
	ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
	ctx = context.WithValue(ctx, goingMutationKey{}, mutation)
	r, err := http.NewRequestWithContext(ctx, call.Method, s.deps.Origins.Canonical()+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	if len(call.Body) != 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	out := &goingAgentResponse{header: make(http.Header)}
	s.goingWrites.ServeHTTP(out, r)
	return agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}
}

func goingWriteRoute(method, pattern string) bool {
	return goingWriteRoutes[[2]string{method, pattern}]
}

func savedGoingWrite(ctx context.Context, q queryer, run string, step int) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `select exists(select from going_plan_landings where run_id = $1::uuid and step = $2)`, run, step).Scan(&found)
	return found, err
}

var errGoingMutation = errors.New("the canonical route did not match the prepared command change")
