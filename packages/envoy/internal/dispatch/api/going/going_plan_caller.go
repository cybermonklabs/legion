package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func (s *Server) serializeGoingWrites(ctx context.Context, id string) (release func(), err error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, core.Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	take := advisorystore.TakeOf(&advisorystore.GoingPlanWrites, advisorystore.Exclusive, advisorystore.Session, id)
	lock, args := take.Fragment()
	unlock, _ := take.Unlock().SQL()
	conn, err := s.Deps.Store.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if err := store.ExecSessionLockWait(ctx, conn.Conn(), lock, args...); err != nil {
		conn.Release()
		return nil, err
	}
	return sync.OnceFunc(func() {
		if err := duty.FreeSessionLock(conn, unlock, args...); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
			s.Log().Warn("dispatch: the write lock of a command run was not freed; its connection was closed instead", "run", id, "error", err)
		}
	}), nil
}

func LockGoingWrites(ctx context.Context, tx pgx.Tx, id string) error {
	return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtextextended('going_plan_writes:' || $1, 0)`, Arg: id})
}

func (a *AgentListener) pendingGoingRows(ctx context.Context, caller core.ResolvedCaller, run string) ([]agentwire.PlanRun, bool, error) {
	pool := a.S.Deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, run, model.CanonicalLogin(caller.Actor.ID))
	if err != nil || plan == nil {
		return nil, false, err
	}
	wait := goingRowsWait(plan)
	if plan.State != "approved" {
		rows, err := a.unroutedFiledRows(ctx, run, plan, nil)
		return rows, wait, err
	}
	if err := Of(a.S).renewGoingApproval(ctx, run, plan.Number, caller.Actor.ID, nil); err != nil {
		return nil, false, err
	}
	reader, err := Of(a.S).GoingPlanReader(ctx, pool, caller.Actor)
	if err != nil {
		return nil, false, err
	}
	reader.Lookups.Lists = &goingplan.ListReads{}
	landings, err := goingplan.Landings(ctx, pool, run)
	if err != nil {
		return nil, false, err
	}
	landed := make(map[int]bool)
	for _, l := range landings {
		landed[l.Row] = landed[l.Row] || l.Plan == plan.Number
	}
	var rows []agentwire.PlanRun
	for _, row := range plan.Rows {
		lost := row.State == "unknown" && goingplan.IsCall(row.Tool) && !landed[row.Number]
		if row.State != "approved" && !lost {
			continue
		}
		if err := goingplan.CheckVisibility(ctx, reader.Lookups, row); err != nil {
			return nil, false, err
		}
		rows = append(rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number}, Tool: row.Tool, Arguments: row.Arguments, Tries: row.Tries})
	}
	rows, err = a.unroutedFiledRows(ctx, run, plan, rows)
	return rows, wait, err
}

type goingTry struct {
	final, spent bool
	named        *agentwire.Error
}

func (a *AgentListener) callApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted core.ResolvedCaller, try goingTry) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	leave, err := a.rows.enter(ctx, request.Run)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer leave()
	ctx = store.WithTurnClock(ctx)
	for {
		var busy time.Duration
		answer, refusal := a.tryApprovedRow(ctx, request, admitted, try, &busy)
		if busy == 0 {
			return answer, refusal
		}
		if err := a.S.Clock().Sleep(ctx, busy); err != nil {
			return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
}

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

func (a *AgentListener) tryApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted core.ResolvedCaller, try goingTry, busy *time.Duration) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	var none agentwire.CallAnswer
	denied := func(reason string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
		Of(a.S).logGoingWriteRefused(request, reason)
		return none, GoingAgentRefusal(apicode.AgentWriteNotApproved, "%s", reason)
	}
	unless := func(err error, reason string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
		return none, Of(a.S).goingRowCheckRefusal(request.Run, reason, err)
	}
	if request.Row == nil || request.Step < 1 || request.Call < 1 {
		return denied("a write needs an approved row and a positive call key")
	}
	if err := Of(a.S).renewGoingApproval(ctx, request.Run, request.Row.Plan, admitted.Actor.ID, &request.Row.Row); err != nil {
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable):
			return none, GoingAgentRefusal(apicode.AgentSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case goingApprovalDenied(err):
			return denied("the reviewer's sign-in is no longer current")
		default:
			return none, GoingAgentRefusal(apicode.AgentCallFailed, "the server could not check the approved row")
		}
	}
	defer store.ReportDeadline(ctx, a.S.Log(), GoingCallTime, "the write of a command run's approved row")
	release, err := Of(a.S).serializeGoingWrites(ctx, request.Run)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer release()
	var sights goingplan.Sights
	if goingplan.IsCall(request.Tool) && !Of(a.S).goingKeptCall(request.Arguments) {
		sights = a.goingRowSights(ctx, request)
	}
	pool := a.S.Deps.Store.Pool
	caller, refused := a.authorizeCallOn(ctx, pool, request, false)
	if refused != nil {
		return none, refused
	}
	plan, err := goingplan.PlanOf(ctx, pool, request.Run, model.CanonicalLogin(caller.Actor.ID))
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if plan == nil || plan.Number != request.Row.Plan || request.Row.Row < 0 || request.Row.Row >= len(plan.Rows) {
		return denied("the call does not name a row of the run's current plan")
	}
	row := plan.Rows[request.Row.Row]
	if row.Tool != request.Tool || !goingplan.SameValue(row.Arguments, request.Arguments) {
		return denied("the tool and arguments must match the approved row")
	}
	backend, err := Of(a.S).GoingPlanBackend(ctx, pool, caller.Actor)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if goingplan.IsCall(row.Tool) {
		backend.Lookups.Sights = sights
	}
	if plan.State == "approved" && row.State == "unknown" && goingplan.IsCall(row.Tool) {
		return a.finishUnknownCall(ctx, request, goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call}, goingRowUnknownWords)
	}
	landings, err := goingplan.Landings(ctx, pool, request.Run)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	var committed bool
	if goingplan.IsCall(row.Tool) && !row.Kept() {
		if committed, _, err = a.goingCallKeyHeld(ctx, pool, model.CanonicalLogin(caller.Actor.ID), request.Run, plan.Number, row, landings); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	if err := goingplan.CheckVisibility(ctx, backend.Lookups, row); err != nil {
		refused := Of(a.S).goingRowCheckRefusal(request.Run, "the row's target is no longer available", err)
		if !committed || plan.State != "approved" || row.State != "approved" || !refused.HasCode(apicode.AgentWriteNotApproved) {
			return none, refused
		}
		kept, err := a.finishGoingCall(ctx, request, goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call,
			Answer: agentwire.CallAnswer{Status: http.StatusForbidden, ContentType: "application/json", Body: apirefusal.AgentBody(apicode.AgentWriteNotApproved, refused.Message)}}, "failed", true)
		if err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return kept, nil
	}
	for _, l := range landings {
		sameRow := l.Plan == plan.Number && l.Row == row.Number
		sameKey := l.Step == request.Step && l.Call == request.Call
		if sameRow && sameKey {
			if l.Effect != nil && l.Effect.Kind == "create" {
				if _, err := backend.IssueForAPI(ctx, l.Effect.Item); err != nil {
					return unless(err, "the created issue is no longer available")
				}
			}
			if l.Answer.Status == http.StatusFailedDependency {
				return none, GoingAgentRefusal(apicode.AgentRowSkipped, "a required change did not land")
			}
			if refusal := a.routeFiled(ctx, request, caller, try, l); refusal != nil {
				return none, refusal
			}
			return backend.landedAnswer(l.Answer), nil
		}
		if sameRow && !sameKey {
			_, waits, err := a.filedRouteWaits(ctx, pool, request.Run, l)
			if err != nil {
				return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
			if waits {
				if refusal := a.routeFiled(ctx, request, caller, try, l); refusal != nil {
					return none, refusal
				}
				return backend.landedAnswer(l.Answer), nil
			}
		}
		if sameRow || sameKey {
			return denied("the row or the call key has already run")
		}
	}
	created := goingCreatedRecords(plan.Number, landings)
	if plan.State != "approved" || row.State != "approved" {
		return denied("this row is not approved for execution")
	}
	if err := Of(a.S).confirmGoingApproval(ctx, pool, request.Run, plan.Number, caller.Actor.ID); err != nil {
		return unless(err, "the reviewer's sign-in is no longer current")
	}
	for _, earlier := range plan.Rows[:row.Number] {
		if earlier.State == "approved" {
			return denied("approved rows run in their presented order")
		}
	}
	landing := goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call}
	skip := func(why string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
		landing.Answer = agentwire.CallAnswer{Status: http.StatusFailedDependency, Body: apirefusal.AgentBody(apicode.AgentRowSkipped, why)}
		if _, err := a.finishGoingCall(ctx, request, landing, "skipped", false); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, GoingAgentRefusal(apicode.AgentRowSkipped, "%s", why)
	}
	for _, need := range row.Needs {
		switch plan.Rows[need].State {
		case "failed", "skipped":
			return skip(fmt.Sprintf("Change %d was not made, and this one needs it.", need+1))
		case "unknown":
			return skip(fmt.Sprintf("Change %d may not have been made, and this one needs it.", need+1))
		case "done":
		default:
			return denied("a required earlier row has not run")
		}
	}
	worded := goingRowWorded(a.S.GoingAPI, row.Arguments)
	if worded {
		lost, err := Of(a.S).HidesRunWords(ctx, caller.Actor, request.Run)
		if err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if lost {
			return skip(goingRowWordsLost)
		}
	}
	resolved, err := goingplan.ResolveCreates(row, created)
	if err != nil {
		words, failed := a.planWords(request.Run, err)
		if failed != nil {
			return none, failed
		}
		return skip(words)
	}
	before, err := backend.Observe(ctx, row.Change())
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if !committed && !goingplan.SameSinceShown(backend.Lookups.Catalogue, row, before, *plan, landings) {
		return none, a.refreshGoingRow(ctx, request, backend.viewer, *plan, row.Number, before)
	}
	a.S.Hooks.RunAfterGoingObserve(ctx, row.Item)
	if err := backend.Authorize(ctx, resolved.Change(), plan.Rows[:row.Number]); err != nil {
		return unless(err, "the run's person can no longer make this change")
	}
	resolved.Document = goingplan.DocumentLeft(resolved, *plan, landings)
	calls, err := goingplan.Translate(ctx, backend.Lookups, resolved)
	if errors.Is(err, goingplan.ErrNothingShown) {
		return none, a.refreshGoingRow(ctx, request, backend.viewer, *plan, row.Number, before)
	}
	if err != nil {
		return unless(err, "the approved row no longer translates to one route")
	}
	if len(calls) != 1 {
		return denied("the approved row no longer translates to one route")
	}
	moved := func() *apirefusal.AgentRefusal {
		reader, err := Of(a.S).GoingPlanReader(ctx, pool, caller.Actor)
		if err != nil {
			return nil
		}
		fresh, err := reader.Observe(ctx, row.Change())
		if err != nil || goingplan.SameSinceShown(reader.Lookups.Catalogue, row, fresh, *plan, landings) {
			return nil
		}
		return a.refreshGoingRow(ctx, request, reader.viewer, *plan, row.Number, fresh)
	}
	if goingplan.IsCall(row.Tool) && !row.Kept() {
		shown := resolved.Observation
		resolved.Observation = before
		if !goingplan.SameValue(resolved.Arguments, row.Arguments) {
			if resolved.Observation, err = backend.Observe(ctx, resolved.Change()); err != nil {
				return unless(err, "the row's target is no longer available")
			}
		}
		call := calls[0]
		call.IfMatch = resolved.Observation.Tag
		if committed {
			resolved.Observation = shown
		}
		var guard *goingWordsGuard
		if worded {
			guard = a.goingWordsGuard(caller.Actor, request.Run)
		}
		return a.carryOutCall(ctx, request, caller, try, plan.Number, resolved, call, backend.Lookups, busy, guard, moved)
	}
	mutation := &core.GoingRouteMutation{Item: row.Item, Fields: row.Fields, Made: slices.Collect(maps.Values(created))}
	if row.Issue != "" {
		issue, err := backend.IssueForAPI(ctx, row.Item)
		if err != nil {
			return unless(err, "the issue is no longer available")
		}
		mutation.Sequence = &issue.LastSeq
	}
	var words goingWordsGuard
	autoReviewed := row.Review != nil && row.Review.Outcome == goingplan.ReviewPassed
	var waitsAgain string
	var storing sync.Mutex
	var stored []int64
	writeCtx := ctx
	if autoReviewed {
		writeCtx = store.WithStoredEvents(ctx, func(id int64) {
			storing.Lock()
			defer storing.Unlock()
			stored = append(stored, id)
		})
	}
	if autoReviewed && row.Class == goingtools.Claim {
		mutation.BeforeIssue = func(ctx context.Context, tx pgx.Tx) error {
			reason, err := Of(a.S).autoReviewHolds(ctx, tx, row, model.CanonicalLogin(caller.Actor.ID))
			if err == nil && reason != "" {
				waitsAgain, err = reason, errAutoReviewWaits()
			}
			return err
		}
	}
	mutation.Keep = func(ctx context.Context, tx pgx.Tx, kept core.GoingKept) error {
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return err
		}
		current, refused := a.authorizeCallOn(ctx, tx, request, true)
		switch {
		case refused.HasCode(apicode.AgentSignInUnavailable):
			return identity.ErrSignInUnavailable
		case refused.HasCode(apicode.AgentGrantEnded):
			return core.Errorf(apicode.GoingPlanChanged, "your sign-in ended")
		case refused != nil:
			return refused
		}
		if err := Of(a.S).confirmGoingApproval(ctx, tx, request.Run, plan.Number, current.Actor.ID); err != nil {
			return err
		}
		reader, err := Of(a.S).GoingPlanReader(ctx, tx, current.Actor)
		if err != nil {
			return err
		}
		if err := goingplan.CheckVisibility(ctx, reader.Lookups, row); err != nil {
			return err
		}
		if worded {
			if err := words.lostIn(ctx, reader, request.Run); err != nil {
				return err
			}
		}
		if kept.Effect != nil && kept.Effect.Kind == "claim" {
			if held := kept.Effect.Before["claim"]; string(held) != "null" && !goingplan.SameValue(held, core.GoingValue(before.Claim)) {
				return core.ErrIssueChanged()
			}
		}
		if autoReviewed {
			storing.Lock()
			ids := slices.Clone(stored)
			storing.Unlock()
			reason, err := Of(a.S).autoReviewWritten(ctx, tx, row, model.CanonicalLogin(caller.Actor.ID), ids)
			if err != nil {
				return err
			}
			if reason != "" {
				waitsAgain = reason
				return errAutoReviewWaits()
			}
		}
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return err
		}
		landed := landing
		landed.Answer, landed.Effect = goingLandedAnswer(kept.Status, kept.Effect), kept.Effect
		if kept.Body != nil {
			landed.Answer.Body = kept.Body
		}
		return goingplan.KeepLanding(ctx, tx, request.Run, landed, "done")
	}
	writing, written := goingWriteTime(core.WithoutAuthTime(writeCtx), try)
	defer written()
	answer, code, wait := Of(a.S).ServeGoingWrite(writing, caller, calls[0], mutation)
	if wait > 0 {
		if !a.Plans {
			*busy = wait
			return none, nil
		}
	}
	if words.lost.Load() {
		return skip(goingRowWordsLost)
	}
	if waitsAgain != "" {
		return none, a.autoReviewWaitsAgain(ctx, request, *plan, row.Number, waitsAgain)
	}
	landings, err = goingplan.Landings(ctx, pool, request.Run)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	for _, l := range landings {
		if l.Plan == landing.Plan && l.Row == landing.Row {
			if refusal := a.routeFiled(ctx, request, caller, try, l); refusal != nil {
				return none, refusal
			}
			return l.Answer, nil
		}
	}
	if answer.Status == http.StatusConflict && code == apicode.IssueChanged {
		reader, err := Of(a.S).GoingPlanReader(ctx, pool, caller.Actor)
		if err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		fresh, err := reader.Observe(ctx, row.Change())
		if err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, a.refreshGoingRow(ctx, request, reader.viewer, *plan, row.Number, fresh)
	}
	if answer.Status < 400 {
		return none, GoingAgentRefusal(apicode.AgentCallFailed, "the canonical route did not record the row's outcome")
	}
	named := !code.IsZero() && code != apicode.InternalError
	refusedAs := func(agentCode apicode.Code) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
		return none, apirefusal.AgentError(agentCode, goingRouteWords(answer), code.Name())
	}
	switch {
	case code == apicode.SigninUnavailable:
		return refusedAs(apicode.AgentSignInUnavailable)
	case answer.Challenge != nil:
		return none, goingScopeEnded(answer)
	case !try.final && named && (answer.Status >= 500 || goingPassingCodes[code]):
		return refusedAs(apicode.AgentCallFailed)
	case !try.final && answer.Status >= 500:
		return none, GoingAgentRefusal(apicode.AgentCallFailed, "the canonical route did not record the row's outcome")
	}
	if answer.Status == http.StatusConflict {
		if refusal := moved(); refusal != nil {
			return none, refusal
		}
	}
	if code == apicode.WriteConflict {
		a.S.Log().Error(goingTriesEndedInConflict, "run", request.Run, "row", row.Number)
	}
	told := GoingAnswerMessage(code, answer)
	if !named && answer.Status >= 500 {
		code, told = try.refusal()
	}
	if code.IsZero() {
		code = apicode.AgentCallFailed
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: apirefusal.AgentBody(code, told), ContentType: "application/json"}
	kept, err := a.finishGoingCall(ctx, request, landing, "failed", false)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return kept, nil
}

func goingWriteTime(ctx context.Context, try goingTry) (context.Context, context.CancelFunc) {
	end, bounded := ctx.Deadline()
	if !try.final || !bounded {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, end.Add(-min(goingStoreTime, time.Until(end)/2)))
}

func (try goingTry) refusal() (apicode.Code, string) {
	if try.named != nil {
		if code, known := apicode.ByName(try.named.Reason); known {
			return code, try.named.Message
		}
	}
	return apicode.InternalError, goingRowUnwrittenWords
}

var goingPassingCodes = map[apicode.Code]bool{
	apicode.ClaimContended:  true,
	apicode.DocNewerContent: true,
	apicode.EditQueueFull:   true,
	apicode.ParentContended: true,
	apicode.RankContended:   true,
	apicode.RouteChanged:    true,
}

var goingRetryCodes = func() map[apicode.Code]bool {
	codes := maps.Clone(goingPassingCodes)
	for _, code := range []apicode.Code{
		apicode.BrokerTokenRateLimited,
		apicode.AskAnswerChanged,
		apicode.AskEdited,
		apicode.DecisionChanged,
		apicode.PriorityChanged,
		apicode.StateStale,
		apicode.PreconditionFailed,
		apicode.IssueChanged,
		apicode.AdvancesRevision,
		apicode.CloseRevisionStale,
		apicode.PrivacyRevisionStale,
		apicode.ReviewVersionMoved,
		apicode.DocumentDeletedSinceRead,
		apicode.EditLostToConcurrentChange,
		apicode.BlockIndexOwed,
		apicode.NodeChanged,
		apicode.CheckContended,
		apicode.DeleteContended,
		apicode.GrantMoving,
		apicode.MachineLoginApprovalInFlight,
		apicode.MessageTargetChanged,
		apicode.IssueCloseBasisChanged,
		apicode.ResultSupersessionConflict,
		apicode.GoingPlanChanged,
		apicode.AgentNoAnswer,
		apicode.AgentHistoryNoAnswer,
	} {
		codes[code] = true
	}
	return codes
}()

func goingRowRetries(status int, name string) bool {
	if status >= http.StatusInternalServerError {
		return true
	}
	code, known := apicode.ByName(name)
	return known && goingRetryCodes[code]
}

// GoingAnswerMessage is the sentence that a kept row, or the answer to an undo, gives for a route's
// refusal: a fixed sentence where the route's own words may name a claim's holder, and the route's
// words otherwise (goingRouteWords).
func GoingAnswerMessage(code apicode.Code, answer agentwire.CallAnswer) string {
	switch {
	case slices.Contains(core.HolderRefusals, code):
		return core.HeldByAnotherWords
	case code == apicode.EnvoyUnavailable:
		return goingRowRefusedWords
	}
	return goingRouteWords(answer)
}

func goingRouteWords(answer agentwire.CallAnswer) string {
	var told struct{ Error string }
	if json.Unmarshal(answer.Body, &told) != nil || told.Error == "" {
		return goingRowRefusedWords
	}
	return told.Error
}

func goingLandedAnswer(status int, effect *goingplan.Effect) agentwire.CallAnswer {
	if effect == nil {
		return goingUnchangedAnswer(status)
	}
	answer := agentwire.CallAnswer{Status: status, ContentType: "application/json"}
	if status != http.StatusNoContent {
		body := map[string]string{}
		if effect.Kind == "create" {
			body["key"] = effect.Item
		}
		answer.Body, _ = json.Marshal(body)
	}
	return answer
}

const goingAlreadySoWords = "It already was so."

func goingUnchangedAnswer(status int) agentwire.CallAnswer {
	body, _ := json.Marshal(goingUnchanged{Message: goingAlreadySoWords, Unchanged: true})
	return agentwire.CallAnswer{Status: status, ContentType: "application/json", Body: body}
}

type goingUnchanged struct {
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
	Unchanged bool   `json:"unchanged"`
}

func (a *AgentListener) finishGoingCall(ctx context.Context, req agentwire.CallRequest, landing goingplan.Landing, state string, unsent bool) (agentwire.CallAnswer, error) {
	var none agentwire.CallAnswer
	tx, err := a.S.Begin(ctx)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken); errors.Is(err, pgx.ErrNoRows) && !unsent {
		return a.keepEndedRunLanding(ctx, tx, req, landing, state)
	} else if err != nil {
		return none, err
	}
	landed, err := goingplan.Landings(ctx, tx, req.Run)
	if err != nil {
		return none, err
	}
	for _, l := range landed {
		if l.Plan == landing.Plan && l.Row == landing.Row {
			return l.Answer, nil
		}
	}
	failing := state == "failed"
	if unsent {
		approved, err := goingplan.RowApproved(ctx, tx, req.Run, landing.Plan, landing.Row)
		if err != nil {
			return none, err
		}
		if !approved {
			landing.Answer = agentwire.CallAnswer{Status: http.StatusAccepted, ContentType: "application/json",
				Body: apirefusal.AgentBody(apicode.AgentCallUnknown, goingRowUnknownWords)}
			state = "unknown"
		} else {
			landing.Answer, state = a.unmadeCallOutcome(ctx, tx, req, landing.Answer)
		}
	}
	if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil && !(failing && refusal.HasCode(apicode.AgentSignInUnavailable)) {
		return none, refusal
	}
	lease, err := goingrun.ReadLease(ctx, tx, req.Run, req.LeaseToken)
	if err != nil {
		return none, err
	}
	if err := Of(a.S).confirmGoingApproval(ctx, tx, req.Run, landing.Plan, lease.Login); err != nil && !(failing && errors.Is(err, identity.ErrSignInUnavailable)) {
		return none, err
	}
	if err := goingplan.KeepLanding(ctx, tx, req.Run, landing, state); err != nil {
		return none, err
	}
	return landing.Answer, tx.Commit(ctx)
}

func (a *AgentListener) keepEndedRunLanding(ctx context.Context, tx pgx.Tx, req agentwire.CallRequest, landing goingplan.Landing, state string) (agentwire.CallAnswer, error) {
	var none agentwire.CallAnswer
	ended, err := goingrun.LockEnded(ctx, tx, req.Run)
	if err != nil {
		return none, err
	}
	if !ended {
		return none, pgx.ErrNoRows
	}
	landed, err := goingplan.Landings(ctx, tx, req.Run)
	if err != nil {
		return none, err
	}
	for _, l := range landed {
		if l.Plan == landing.Plan && l.Row == landing.Row {
			return l.Answer, nil
		}
	}
	if state != "done" && state != "unknown" {
		approved, err := goingplan.RowApproved(ctx, tx, req.Run, landing.Plan, landing.Row)
		if err != nil {
			return none, err
		}
		if approved {
			return none, pgx.ErrNoRows
		}
	}
	if err := goingplan.KeepLanding(ctx, tx, req.Run, landing, state); err != nil {
		return none, err
	}
	return landing.Answer, tx.Commit(ctx)
}

func (a *AgentListener) refreshGoingRow(ctx context.Context, req agentwire.CallRequest, seen model.Viewer, plan goingplan.Plan, index int, before goingplan.Observation) *apirefusal.AgentRefusal {
	tx, err := a.S.Begin(ctx)
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, req.Run, err)
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken); err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, req.Run, err)
	}
	caller, refusal := a.authorizeCallOn(ctx, tx, req, true)
	if refusal != nil {
		return refusal
	}
	plan.State = "waiting"
	plan.Rows[index].State, plan.Rows[index].Observation, plan.Rows[index].ChangedSinceApproval = "waiting", before, true
	if review := plan.Rows[index].Review; review != nil && review.Outcome == goingplan.ReviewPassed {
		reason, err := Of(a.S).autoReviewHolds(ctx, tx, plan.Rows[index], model.CanonicalLogin(caller.Actor.ID))
		if err != nil {
			return Of(a.S).GoingWorkerError(agentwire.CallCall, req.Run, err)
		}
		if reason != "" {
			waits := reviewWaits(reason)
			plan.Rows[index].Review = &waits
		}
	}
	plan.Version, err = goingplan.Version(plan)
	if err == nil {
		err = goingplan.UpdateReview(ctx, tx, plan)
	}
	if err == nil {
		err = goingrun.PlanFrame(ctx, tx, req.Run, plan.Number, plan.State)
	}
	var row []byte
	if err == nil {
		row, err = json.Marshal(plan.Rows[index])
	}
	if err == nil {
		caller, refusal := a.authorizeCallOn(ctx, tx, req, true)
		if refusal != nil {
			return refusal
		}
		err = goingrun.NoteSources(ctx, tx, req.Run, req.LeaseToken, caller.Actor, seen, sourcesShownIn(row))
	}
	if err == nil {
		err = goingrun.ResumePlan(ctx, tx, req.Run, "waiting")
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, req.Run, err)
	}
	return GoingAgentRefusal(apicode.AgentRowWaits, "the target changed after approval; review the updated plan")
}

func (s *Server) confirmGoingApproval(ctx context.Context, q core.Queryer, run string, plan int, login string) error {
	return s.goingApprovalStands(ctx, q, run, plan, login, true, CurrentGoingMembership)
}

func (s *Server) goingApprovalStands(ctx context.Context, q core.Queryer, run string, plan int, login string, hold bool, check goingMembershipCheck) error {
	approval, err := readGoingApproval(ctx, q, run, plan, login, nil)
	if err != nil || approval.Kind != core.GoingGrantSignIn {
		return err
	}
	err = s.GoingSignInStands(ctx, q, approval, hold, check)
	if goingApprovalDenied(err) {
		return core.Errorf(apicode.GoingPlanChanged, "your sign-in ended")
	}
	return err
}

func (s *Server) logGoingWriteRefused(request agentwire.CallRequest, reason string) {
	fields := []any{"run", request.Run, "step", request.Step, "call", request.Call, "tool", request.Tool, "reason", reason}
	if request.Row != nil {
		fields = append(fields, "plan", request.Row.Plan, "row", request.Row.Row)
	}
	s.Log().Warn("dispatch: the server refused a command-bar write outside its approved plan", fields...)
}

func (s *Server) goingRowCheckRefusal(run, reason string, err error) *apirefusal.AgentRefusal {
	var typed *apicode.Refused
	switch {
	case errors.Is(err, identity.ErrSignInUnavailable):
		return GoingAgentRefusal(apicode.AgentSignInUnavailable, "the server could not confirm the reviewer's sign-in")
	case goingApprovalDenied(err), errors.As(err, &typed) && typed.Code.Status() < http.StatusInternalServerError:
		return GoingAgentRefusal(apicode.AgentWriteNotApproved, "%s", reason)
	default:
		return s.GoingWorkerError(agentwire.CallCall, run, err)
	}
}

func goingApprovalDenied(err error) bool {
	var ended GoingGrantEnded
	var refused goingplan.Refusal
	return errors.As(err, &ended) || errors.As(err, &refused) ||
		errors.Is(err, core.ErrGoingMutation) || errors.Is(err, pgx.ErrNoRows)
}

func (s *Server) renewGoingApproval(ctx context.Context, run string, plan int, login string, row *int) error {
	pool := s.Deps.Store.Pool
	approval, err := readGoingApproval(ctx, pool, run, plan, login, row)
	if row != nil && errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || approval.Kind != core.GoingGrantSignIn {
		return err
	}
	return s.GoingSignInStands(ctx, pool, approval, true, refreshGoingMembership)
}

func readGoingApproval(ctx context.Context, q core.Queryer, run string, plan int, login string, pendingRow *int) (core.GoingGrant, error) {
	approval := core.GoingGrant{Login: model.CanonicalLogin(login)}
	var kind *string
	err := q.QueryRow(ctx, `select p.approver_kind, p.approver_generation, p.approver_expires_at
		from going_plans p where p.run_id = $1::uuid and p.plan = $2
		and ($3::int is null or (p.state = 'approved' and exists (
			select 1 from going_plan_rows r where r.run_id = p.run_id and r.plan = p.plan
			and r.row = $3 and r.state = 'approved'
		)))`, run, plan, pendingRow).Scan(&kind, &approval.Generation, &approval.Expires)
	if err != nil {
		return core.GoingGrant{}, err
	}
	if kind == nil {
		return core.GoingGrant{}, core.ErrGoingMutation
	}
	approval.Kind = *kind
	return approval, nil
}

func (s *Server) ServeGoingWrite(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, mutation *core.GoingRouteMutation) (agentwire.CallAnswer, apicode.Code, time.Duration) {
	return s.sendGoingWrite(withGoingMutation(ctx, mutation), caller, call, nil, nil)
}

func (s *Server) ServeGoingReversal(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, mutation *core.GoingRouteMutation) (agentwire.CallAnswer, apicode.Code, error) {
	for {
		answer, code, busy := s.ServeGoingWrite(ctx, caller, call, mutation)
		if busy == 0 {
			return answer, code, nil
		}
		if err := s.Clock().Sleep(ctx, busy); err != nil {
			return answer, code, err
		}
	}
}

func (a *AgentListener) savedGoingWrite(ctx context.Context, run string, step int) (bool, error) {
	var found bool
	err := a.S.Deps.Store.Pool.QueryRow(ctx, `select exists(select from going_plan_landings where run_id = $1::uuid and step = $2)`, run, step).Scan(&found)
	return found, err
}
