package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ctxlock"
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
	if err := store.AllowIdle(ctx, tx, goingCallTime); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func lockGoingWrites(ctx context.Context, tx pgx.Tx, id string) error {
	return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtextextended('going_plan_writes:' || $1, 0)`, Arg: id})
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

// callApprovedRow carries out one row of an approved plan. A busy item refuses the row's write with
// nothing stored, so that refusal says nothing of the change: the row stays approved and starts
// again, from its first check, until the time of its call is over. It holds no connection between
// two tries, and a call for a later row of the run waits until it has ended.
func (a *AgentListener) callApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	leave, err := a.rows.enter(ctx, request.Run)
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer leave()
	for {
		var busy time.Duration
		answer, refusal := a.tryApprovedRow(ctx, request, admitted, &busy)
		if busy == 0 {
			return answer, refusal
		}
		if err := a.s.clock().Sleep(ctx, busy); err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
}

// rowsInOrder lets one call at a time carry out a row of a run. The transaction that orders the
// writes of a run ends between two tries of a row, and a call for the next row that came in there
// would be refused, since the row before it still has to run.
type rowsInOrder struct {
	mu   sync.Mutex
	runs map[string]*rowTurn
}

type rowTurn struct {
	calls int
	lock  ctxlock.Mutex
}

func (o *rowsInOrder) enter(ctx context.Context, run string) (leave func(), err error) {
	o.mu.Lock()
	turn := o.runs[run]
	if turn == nil {
		if o.runs == nil {
			o.runs = make(map[string]*rowTurn)
		}
		turn = &rowTurn{}
		o.runs[run] = turn
	}
	turn.calls++
	o.mu.Unlock()
	forget := func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if turn.calls--; turn.calls == 0 {
			delete(o.runs, run)
		}
	}
	if err := turn.lock.LockContext(ctx); err != nil {
		forget()
		return nil, err
	}
	return func() {
		turn.lock.Unlock()
		forget()
	}, nil
}

// tryApprovedRow sets busy, how long to wait before the next try, where a busy item refused the row.
func (a *AgentListener) tryApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted resolvedCaller, busy *time.Duration) (agentwire.CallAnswer, *agentwire.Error) {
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
	defer store.ReportDeadline(ctx, a.s.log(), goingCallTime, "the write of a command run's approved row")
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
		var ended *apiError
		if goingApprovalDenied(err) || errors.As(err, &ended) {
			return denied("the reviewer's sign-in is no longer current")
		}
		return none, goingAgentRefusal(agentwire.CodeCallFailed, "the server could not check the approved row")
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
	if !goingplan.SameBefore(row.Observation, before) {
		return none, a.refreshGoingRow(ctx, request, *plan, row.Number, before)
	}
	if err := backend.Authorize(ctx, resolved.Change(), plan.Rows[:row.Number]); err != nil {
		return denied("the run's person can no longer make this change")
	}
	calls, err := goingplan.Translate(ctx, backend.lookups, resolved)
	if err != nil || len(calls) != 1 {
		return denied("the approved row no longer translates to one route")
	}
	mutation := &goingRouteMutation{item: row.Item, fields: row.Fields, session: backend.lookups.SessionID}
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
		landing.Answer = goingLandedAnswer(status, effect)
		if mutation.answerBody != nil {
			landing.Answer.Body = mutation.answerBody
		}
		landing.Effect = effect
		return goingplan.KeepLanding(ctx, tx, request.Run, landing, "done")
	}
	answer, wait := a.s.serveGoingWrite(ctx, caller, calls[0], mutation)
	if wait > 0 {
		*busy = wait
		return none, nil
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
		reader, err := a.s.goingPlanReader(ctx, guard, caller.actor)
		if err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		fresh, err := reader.Observe(ctx, row.Change())
		var refused goingplan.Refusal
		switch {
		case err == nil && (!documentConflict || !goingplan.SameBefore(row.Observation, fresh)):
			return none, a.refreshGoingRow(ctx, request, *plan, row.Number, fresh)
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
	tx, err := a.s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken); err != nil {
		return err
	}
	if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil {
		return refusal
	}
	lease, err := goingrun.ReadLease(ctx, tx, req.Run, req.LeaseToken)
	if err != nil {
		return err
	}
	if err := a.s.confirmGoingApproval(ctx, tx, req.Run, landing.Plan, lease.Login); err != nil {
		return err
	}
	if err := goingplan.KeepLanding(ctx, tx, req.Run, landing, state); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (a *AgentListener) refreshGoingRow(ctx context.Context, req agentwire.CallRequest, plan goingplan.Plan, index int, before goingplan.Observation) *agentwire.Error {
	tx, err := a.s.begin(ctx)
	if err != nil {
		return goingWorkerError(agentwire.CallCall, req.Run, err)
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken); err != nil {
		return goingWorkerError(agentwire.CallCall, req.Run, err)
	}
	if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil {
		return refusal
	}
	plan.State = "waiting"
	plan.Rows[index].State, plan.Rows[index].Observation = "waiting", before
	plan.Version, err = goingplan.Version(plan)
	if err == nil {
		err = goingplan.UpdateReview(ctx, tx, plan)
	}
	if err == nil {
		err = goingrun.PlanFrame(ctx, tx, req.Run, plan.Number, plan.State)
	}
	if err == nil {
		if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil {
			return refusal
		}
		err = goingrun.ResumePlan(ctx, tx, req.Run, "waiting")
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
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

// serveGoingWrite runs a write route for a row of a plan. The row's run holds a connection meanwhile
// (serializeGoingWrites), so the write waits for a busy item no longer than goingTurnWait. Where such
// an item refused the write (apicode.EditQueueFull), it also answers how long the refusal asks its
// caller to wait.
func (s *server) serveGoingWrite(ctx context.Context, caller resolvedCaller, call goingplan.Call, mutation *goingRouteMutation) (agentwire.CallAnswer, time.Duration) {
	ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
	ctx = context.WithValue(ctx, goingMutationKey{}, mutation)
	ctx = store.WithTurnWait(ctx, cmp.Or(s.goingTurnLimit, goingTurnWait))
	r, err := http.NewRequestWithContext(ctx, call.Method, s.deps.Origins.Canonical()+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}, 0
	}
	if len(call.Body) != 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	out := &goingAgentResponse{header: make(http.Header)}
	s.goingWrites.ServeHTTP(out, r)
	answer := agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}
	if answer.Status != http.StatusTooManyRequests || goingAnswerCode(answer) != apicode.EditQueueFull.Name() {
		return answer, 0
	}
	seconds, _ := strconv.Atoi(out.header.Get("Retry-After"))
	return answer, time.Duration(max(seconds, 1)) * time.Second
}

// serveGoingReversal sends the write that reverses a row again while a busy item refuses it, for as
// long as the call that carried the row out had.
func (s *server) serveGoingReversal(ctx context.Context, caller resolvedCaller, call goingplan.Call, mutation *goingRouteMutation) (agentwire.CallAnswer, error) {
	end := s.clock().Now().Add(goingCallTime)
	for {
		answer, busy := s.serveGoingWrite(ctx, caller, call, mutation)
		if busy == 0 || s.clock().Now().Add(busy).After(end) {
			return answer, nil
		}
		if err := s.clock().Sleep(ctx, busy); err != nil {
			return answer, err
		}
	}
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
