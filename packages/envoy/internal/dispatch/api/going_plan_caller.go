package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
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

func (a *AgentListener) pendingGoingRows(ctx context.Context, caller resolvedCaller, run string) ([]agentwire.PlanRun, error) {
	pool := a.s.deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, run, model.CanonicalLogin(caller.actor.ID))
	if err != nil || plan == nil || plan.State != "approved" {
		return nil, err
	}
	if err := a.s.renewGoingApproval(ctx, run, plan.Number, caller.actor.ID, nil); err != nil {
		return nil, err
	}
	reader, err := a.s.goingPlanReader(ctx, pool, caller.actor)
	if err != nil {
		return nil, err
	}
	var rows []agentwire.PlanRun
	for _, row := range plan.Rows {
		if row.State != "approved" {
			continue
		}
		if err := goingplan.CheckVisibility(ctx, reader.lookups, row); err != nil {
			return nil, err
		}
		rows = append(rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number}, Tool: row.Tool, Arguments: row.Arguments})
	}
	return rows, nil
}

var (
	errGoingRowMoved  = goingRowDenied("the plan changed while preparing the approved change")
	errGoingRowTarget = goingRowDenied("the row's target is no longer available")
)

var goingRefusedForNow = map[string]bool{
	apicode.ClaimContended.Name():  true,
	apicode.DocNewerContent.Name(): true,
	apicode.EditQueueFull.Name():   true,
	apicode.ParentContended.Name(): true,
	apicode.RankContended.Name():   true,
	apicode.RouteChanged.Name():    true,
}

type admittedGoingRow struct {
	caller  resolvedCaller
	plan    goingplan.Plan
	row     goingplan.Row
	created map[int]string
}

type goingRowEnd struct {
	landing goingplan.Landing
	state   string
	fresh   *goingplan.Observation
	refused error
}

func goingRowDenied(reason string) error {
	return goingAgentRefusal(agentwire.CodeWriteNotApproved, "%s", reason)
}

func (a *AgentListener) callApprovedRow(ctx context.Context, request agentwire.CallRequest, person resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	answer, err := a.answerGoingRow(ctx, request, person)
	var refused *agentwire.Error
	if errors.As(err, &refused) {
		return agentwire.CallAnswer{}, refused
	}
	return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
}

func (a *AgentListener) answerGoingRow(ctx context.Context, request agentwire.CallRequest, person resolvedCaller) (agentwire.CallAnswer, error) {
	if request.Row == nil || request.Step < 1 || request.Call < 1 {
		return agentwire.CallAnswer{}, goingRowDenied("a write needs an approved row and a positive call key")
	}
	renewed := a.s.renewGoingApproval(ctx, request.Run, request.Row.Plan, person.actor.ID, &request.Row.Row)
	var admitted *admittedGoingRow
	answer, err := a.withAdmittedGoingRow(ctx, request, renewed, func(_ pgx.Tx, row admittedGoingRow) (agentwire.CallAnswer, error) {
		admitted = &row
		return agentwire.CallAnswer{}, nil
	})
	if admitted == nil {
		return answer, err
	}
	end := a.writeGoingRow(ctx, request, *admitted)
	switch end.state {
	case "done":
		return end.landing.Answer, nil
	case "unknown":
		return agentwire.CallAnswer{}, end.refused
	}
	return a.withAdmittedGoingRow(ctx, request, renewed, func(tx pgx.Tx, current admittedGoingRow) (agentwire.CallAnswer, error) {
		return a.endGoingRow(ctx, tx, request, current, end)
	})
}

func (a *AgentListener) withAdmittedGoingRow(ctx context.Context, request agentwire.CallRequest, renewed error, end func(pgx.Tx, admittedGoingRow) (agentwire.CallAnswer, error)) (agentwire.CallAnswer, error) {
	var none agentwire.CallAnswer
	denied := func(reason string) (agentwire.CallAnswer, error) { return none, goingRowDenied(reason) }
	tx, err := a.s.serializeGoingWrites(ctx, request.Run)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
		return none, err
	}
	caller, refused := a.authorizeCallOn(ctx, tx, request, true)
	if refused != nil {
		return none, refused
	}
	plan, err := goingplan.PlanOf(ctx, tx, request.Run, model.CanonicalLogin(caller.actor.ID))
	if err != nil {
		return none, err
	}
	if plan == nil || plan.Number != request.Row.Plan || request.Row.Row < 0 || request.Row.Row >= len(plan.Rows) {
		return denied("the call does not name a row of the run's current plan")
	}
	row := plan.Rows[request.Row.Row]
	if row.Tool != request.Tool || !goingplan.SameValue(row.Arguments, request.Arguments) {
		return denied("the tool and arguments must match the approved row")
	}
	backend, err := a.s.goingPlanBackend(ctx, tx, caller.actor)
	if err != nil {
		return none, err
	}
	if err := goingplan.CheckVisibility(ctx, backend.lookups, row); err != nil {
		return none, errGoingRowTarget
	}
	landings, err := goingplan.Landings(ctx, tx, request.Run)
	if err != nil {
		return none, err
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
	if err := a.s.confirmGoingApproval(ctx, tx, request.Run, plan.Number, caller.actor.ID); err != nil {
		switch {
		case errors.Is(renewed, identity.ErrSignInUnavailable):
			return none, goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case renewed != nil && !goingApprovalDenied(renewed):
			return none, goingAgentRefusal(agentwire.CodeCallFailed, "the server could not check the approved row")
		}
		return denied("the reviewer's sign-in is no longer current")
	}
	for _, earlier := range plan.Rows[:row.Number] {
		if earlier.State == "approved" {
			return denied("approved rows run in their presented order")
		}
	}
	return end(tx, admittedGoingRow{caller: caller, plan: *plan, row: row, created: created})
}

func (a *AgentListener) writeGoingRow(ctx context.Context, request agentwire.CallRequest, admitted admittedGoingRow) goingRowEnd {
	caller, plan, row := admitted.caller, admitted.plan, admitted.row
	landing := goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call}
	refuse := func(err error) goingRowEnd { return goingRowEnd{refused: err} }
	skip := func(why string) goingRowEnd {
		landing.Answer = agentwire.CallAnswer{Status: http.StatusFailedDependency, Body: goingRowRefusal(agentwire.CodeRowSkipped, why)}
		return goingRowEnd{landing: landing, state: "skipped", refused: goingAgentRefusal(agentwire.CodeRowSkipped, "%s", why)}
	}
	waitAgain := func(fresh goingplan.Observation) goingRowEnd {
		return goingRowEnd{fresh: &fresh, refused: goingAgentRefusal(agentwire.CodeRowWaits, "the target changed after approval; review the updated plan")}
	}
	backend, err := a.s.goingPlanBackend(ctx, a.s.deps.Store.Pool, caller.actor)
	if err != nil {
		return refuse(err)
	}
	for _, need := range row.Needs {
		if state := plan.Rows[need].State; state == "failed" || state == "skipped" {
			return skip(fmt.Sprintf("required row %d did not land", need))
		}
	}
	resolved, err := goingplan.ResolveCreates(row, admitted.created)
	if err != nil {
		return skip(err.Error())
	}
	observe := func(b *planBackend) (goingplan.Observation, error) {
		shown, err := b.observeApproved(ctx, row)
		if shown.Item != "" && (shown.Item != row.Item || shown.Issue != row.Issue) {
			return goingplan.Observation{}, errGoingRowTarget
		}
		return shown, err
	}
	before, err := observe(backend)
	if err != nil {
		var refused goingplan.Refusal
		if row.Class == goingtools.DocumentEdit && errors.As(err, &refused) {
			return refuse(goingRowDenied(refused.Error()))
		}
		return refuse(err)
	}
	if !goingplan.SameBefore(row.Observation, before) {
		return waitAgain(before)
	}
	if err := backend.Authorize(ctx, resolved.Change(), plan.Rows[:row.Number]); err != nil {
		return refuse(goingRowDenied("the run's person can no longer make this change"))
	}
	calls, err := goingplan.Translate(ctx, backend.lookups, resolved)
	if err != nil || len(calls) != 1 {
		return refuse(goingRowDenied("the approved row no longer translates to one route"))
	}
	mutation := &goingRouteMutation{item: row.Item, fields: row.Fields, session: backend.lookups.SessionID}
	if row.Class == goingtools.Link {
		var shown struct{ Following bool }
		if err := json.Unmarshal(before.Before, &shown); err != nil {
			return refuse(err)
		}
		mutation.following = &shown.Following
	} else if row.Class == goingtools.DocumentEdit {
		var base goingDocumentBase
		if err := json.Unmarshal(row.Before, &base); err != nil {
			return refuse(err)
		}
		if base.Token == "" || base.Version <= 0 {
			return refuse(goingRowDenied("the approved row has no guarded document version"))
		}
		mutation.document = &base
		mutation.documentIssue = row.Issue
	} else if row.Issue != "" {
		issue, err := backend.issue(ctx, row.Item)
		if err != nil {
			return refuse(goingRowDenied("the issue is no longer available"))
		}
		mutation.sequence = &issue.LastSeq
	}
	var mutationErr error
	var kept *goingplan.Landing
	mutation.beforeIssue = func(ctx context.Context, tx pgx.Tx) error {
		kept = nil
		mutationErr = a.checkGoingCallSnapshot(ctx, tx, request, plan)
		if mutationErr != nil {
			return errIssueChanged()
		}
		return nil
	}
	mutation.keep = func(ctx context.Context, tx pgx.Tx, effect *goingplan.Effect, status int) error {
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return err
		}
		current, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return refused
		}
		if err := a.s.confirmGoingApproval(ctx, tx, request.Run, plan.Number, current.actor.ID); err != nil {
			return err
		}
		reader, err := a.s.goingPlanReader(ctx, tx, current.actor)
		if err != nil {
			return err
		}
		if err := goingplan.CheckVisibility(ctx, reader.lookups, row); err != nil {
			return err
		}
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return err
		}
		landed := landing
		landed.Answer, landed.Effect = goingLandedAnswer(status, effect), effect
		if mutation.answerBody != nil {
			landed.Answer.Body = mutation.answerBody
		}
		if err := goingplan.KeepLanding(ctx, tx, request.Run, landed, "done"); err != nil {
			return err
		}
		kept = &landed
		return nil
	}
	answer := a.s.serveGoingWrite(ctx, caller, calls[0], mutation)
	if kept != nil {
		landings, err := goingplan.Landings(ctx, a.s.deps.Store.Pool, request.Run)
		if err != nil {
			if answer.Status >= http.StatusOK && answer.Status < http.StatusBadRequest {
				return goingRowEnd{landing: *kept, state: "done"}
			}
			return goingRowEnd{state: "unknown", refused: err}
		}
		for _, l := range landings {
			if l.Plan == landing.Plan && l.Row == landing.Row && l.Step == landing.Step && l.Call == landing.Call {
				return goingRowEnd{landing: l, state: "done"}
			}
		}
	}
	if mutationErr != nil {
		return refuse(mutationErr)
	}
	code := goingAnswerCode(answer)
	documentConflict := row.Class == goingtools.DocumentEdit &&
		(code == apicode.PreconditionFailed.Name() || code == apicode.EditLostToConcurrentChange.Name())
	if answer.Status == http.StatusConflict && (code == apicode.IssueChanged.Name() || documentConflict) {
		reader, err := a.s.goingPlanReader(ctx, a.s.deps.Store.Pool, caller.actor)
		if err != nil {
			return refuse(err)
		}
		fresh, err := observe(reader)
		var refused goingplan.Refusal
		switch {
		case err == nil && (!documentConflict || !goingplan.SameBefore(row.Observation, fresh)):
			return waitAgain(fresh)
		case err != nil && (!documentConflict || !errors.As(err, &refused)):
			return refuse(err)
		}
	}
	if answer.Status < 400 || answer.Status >= 500 || answer.Cut || goingRefusedForNow[code] {
		return refuse(goingAgentRefusal(agentwire.CodeCallFailed, "the canonical route did not record the row's outcome"))
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: goingRowRefusal(code, "the write route refused the approved change"), ContentType: "application/json"}
	return goingRowEnd{landing: landing, state: "failed"}
}

func (a *AgentListener) endGoingRow(ctx context.Context, tx pgx.Tx, request agentwire.CallRequest, current admittedGoingRow, end goingRowEnd) (agentwire.CallAnswer, error) {
	var none agentwire.CallAnswer
	switch {
	case end.state != "":
		if err := goingplan.KeepLanding(ctx, tx, request.Run, end.landing, end.state); err != nil {
			return none, err
		}
	case end.fresh != nil:
		plan, index := current.plan, current.row.Number
		plan.State = "waiting"
		plan.Rows[index].State, plan.Rows[index].Observation = "waiting", *end.fresh
		var err error
		if plan.Version, err = goingplan.Version(plan); err != nil {
			return none, err
		}
		if err := goingplan.UpdateReview(ctx, tx, plan); err != nil {
			return none, err
		}
		if err := goingrun.PlanFrame(ctx, tx, request.Run, plan.Number, plan.State); err != nil {
			return none, err
		}
		if _, refused := a.authorizeCallOn(ctx, tx, request, true); refused != nil {
			return none, refused
		}
		if err := goingrun.ResumePlan(ctx, tx, request.Run, plan.State); err != nil {
			return none, err
		}
	default:
		return none, end.refused
	}
	if err := tx.Commit(ctx); err != nil {
		return none, err
	}
	return end.landing.Answer, end.refused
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

func (a *AgentListener) checkGoingCallSnapshot(ctx context.Context, tx pgx.Tx, request agentwire.CallRequest, plan goingplan.Plan) error {
	if err := lockGoingWrites(ctx, tx, request.Run); err != nil {
		return err
	}
	lease, err := goingrun.ReadLease(ctx, tx, request.Run, request.LeaseToken)
	if err != nil {
		return err
	}
	current, err := goingplan.PlanOf(ctx, tx, request.Run, lease.Login)
	if err != nil {
		return err
	}
	if current == nil || current.Number != plan.Number || current.Version != plan.Version || current.State != plan.State ||
		!slices.EqualFunc(current.Rows, plan.Rows, func(a, b goingplan.Row) bool { return a.State == b.State }) {
		return errGoingRowMoved
	}
	return nil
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

func (a *AgentListener) savedGoingWrite(ctx context.Context, run string, step int) (bool, error) {
	var found bool
	err := a.s.deps.Store.Pool.QueryRow(ctx, `select exists(select from going_plan_landings where run_id = $1::uuid and step = $2)`, run, step).Scan(&found)
	return found, err
}

var errGoingMutation = errors.New("the canonical route did not match the prepared command change")
