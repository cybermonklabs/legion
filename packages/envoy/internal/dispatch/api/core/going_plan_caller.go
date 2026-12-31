package core

import (
	"bytes"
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
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) serializeGoingWrites(ctx context.Context, id string) (pgx.Tx, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := LockGoingWrites(ctx, tx, id); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	if err := store.AllowIdle(ctx, tx, GoingCallTime); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func LockGoingWrites(ctx context.Context, tx pgx.Tx, id string) error {
	return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtextextended('going_plan_writes:' || $1, 0)`, Arg: id})
}

func (a *AgentListener) pendingGoingRows(ctx context.Context, caller ResolvedCaller, run string) ([]agentwire.PlanRun, error) {
	pool := a.S.Deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, run, model.CanonicalLogin(caller.Actor.ID))
	if err != nil || plan == nil || plan.State != "approved" {
		return nil, err
	}
	if err := a.S.renewGoingApproval(ctx, run, plan.Number, caller.Actor.ID, nil); err != nil {
		return nil, err
	}
	reader, err := a.S.GoingPlanReader(ctx, pool, caller.Actor)
	if err != nil {
		return nil, err
	}
	landings, err := goingplan.Landings(ctx, pool, run)
	if err != nil {
		return nil, err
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
			return nil, err
		}
		rows = append(rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number}, Tool: row.Tool, Arguments: row.Arguments})
	}
	return rows, nil
}

type goingTry struct {
	final bool
	named *agentwire.Error
}

func (a *AgentListener) callApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted ResolvedCaller, try goingTry) (agentwire.CallAnswer, *agentwire.Error) {
	leave, err := a.rows.enter(ctx, request.Run)
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer leave()
	for {
		var busy time.Duration
		answer, refusal := a.tryApprovedRow(ctx, request, admitted, try, &busy)
		if busy == 0 {
			return answer, refusal
		}
		if err := a.S.Clock().Sleep(ctx, busy); err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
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

func (a *AgentListener) tryApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted ResolvedCaller, try goingTry, busy *time.Duration) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	denied := func(reason string) (agentwire.CallAnswer, *agentwire.Error) {
		return none, goingAgentRefusal(agentwire.CodeWriteNotApproved, "%s", reason)
	}
	unless := func(err error, reason string) (agentwire.CallAnswer, *agentwire.Error) {
		return none, goingRowCheckRefusal(request.Run, reason, err)
	}
	if request.Row == nil || request.Step < 1 || request.Call < 1 {
		return denied("a write needs an approved row and a positive call key")
	}
	if err := a.S.renewGoingApproval(ctx, request.Run, request.Row.Plan, admitted.Actor.ID, &request.Row.Row); err != nil {
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable):
			return none, goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case GoingApprovalDenied(err):
			return denied("the reviewer's sign-in is no longer current")
		default:
			return none, goingAgentRefusal(agentwire.CodeCallFailed, "the server could not check the approved row")
		}
	}
	defer store.ReportDeadline(ctx, a.S.Log(), GoingCallTime, "the write of a command run's approved row")
	var sights goingplan.Sights
	if goingplan.IsCall(request.Tool) && !a.S.goingKeptCall(request.Arguments) {
		sights = a.goingRowSights(ctx, request)
	}
	guard, err := a.S.serializeGoingWrites(ctx, request.Run)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer guard.Rollback(ctx)
	caller, refused := a.authorizeCallOn(ctx, guard, request, false)
	if refused != nil {
		return none, refused
	}
	plan, err := goingplan.PlanOf(ctx, guard, request.Run, model.CanonicalLogin(caller.Actor.ID))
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
	backend, err := a.S.GoingPlanBackend(ctx, guard, caller.Actor)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if goingplan.IsCall(row.Tool) {
		backend.Lookups.Sights = sights
	}
	if plan.State == "approved" && row.State == "unknown" && goingplan.IsCall(row.Tool) {
		return a.finishUnknownCall(ctx, request, goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call})
	}
	if err := goingplan.CheckVisibility(ctx, backend.Lookups, row); err != nil {
		return unless(err, "the row's target is no longer available")
	}
	landings, err := goingplan.Landings(ctx, guard, request.Run)
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	for _, l := range landings {
		sameRow := l.Plan == plan.Number && l.Row == row.Number
		sameKey := l.Step == request.Step && l.Call == request.Call
		if sameRow && sameKey {
			if l.Effect != nil && l.Effect.Kind == "create" {
				if _, err := backend.Issue(ctx, l.Effect.Item); err != nil {
					return unless(err, "the created issue is no longer available")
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
	}
	created := goingCreatedRecords(plan.Number, landings)
	if plan.State != "approved" || row.State != "approved" {
		return denied("this row is not approved for execution")
	}
	if err := a.S.confirmGoingApproval(ctx, guard, request.Run, plan.Number, caller.Actor.ID); err != nil {
		return unless(err, "the reviewer's sign-in is no longer current")
	}
	for _, earlier := range plan.Rows[:row.Number] {
		if earlier.State == "approved" {
			return denied("approved rows run in their presented order")
		}
	}
	landing := goingplan.Landing{Plan: plan.Number, Row: row.Number, Step: request.Step, Call: request.Call}
	skip := func(why string) (agentwire.CallAnswer, *agentwire.Error) {
		landing.Answer = agentwire.CallAnswer{Status: http.StatusFailedDependency, Body: goingRowRefusal(agentwire.CodeRowSkipped, why)}
		if _, err := a.finishGoingCall(ctx, request, landing, "skipped"); err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, goingAgentRefusal(agentwire.CodeRowSkipped, "%s", why)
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
	worded := !goingplan.SameValue(row.Arguments, WithoutWords(row.Arguments))
	if worded {
		lost, err := a.S.HidesRunWords(ctx, caller.Actor, request.Run)
		if err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if lost {
			return skip(goingRowWordsLost)
		}
	}
	resolved, err := goingplan.ResolveCreates(row, created)
	if err != nil {
		return skip(err.Error())
	}
	before, err := backend.Observe(ctx, row.Change())
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if !goingplan.SameSinceShown(row, before, *plan, landings) {
		return none, a.refreshGoingRow(ctx, request, *plan, row.Number, before)
	}
	if err := backend.Authorize(ctx, resolved.Change(), plan.Rows[:row.Number]); err != nil {
		return unless(err, "the run's person can no longer make this change")
	}
	calls, err := goingplan.Translate(ctx, backend.Lookups, resolved)
	if err != nil {
		return unless(err, "the approved row no longer translates to one route")
	}
	if len(calls) != 1 {
		return denied("the approved row no longer translates to one route")
	}
	if goingplan.IsCall(row.Tool) && !row.Kept() {
		resolved.Observation = before
		if !goingplan.SameValue(resolved.Arguments, row.Arguments) {
			if resolved.Observation, err = backend.Observe(ctx, resolved.Change()); err != nil {
				return unless(err, "the row's target is no longer available")
			}
		}
		call := calls[0]
		call.IfMatch = resolved.Observation.Tag
		return a.carryOutCall(ctx, request, caller, try, plan.Number, resolved, call, backend.Lookups, busy)
	}
	mutation := &GoingRouteMutation{Item: row.Item, Fields: row.Fields, made: slices.Collect(maps.Values(created))}
	if row.Issue != "" {
		issue, err := backend.Issue(ctx, row.Item)
		if err != nil {
			return unless(err, "the issue is no longer available")
		}
		mutation.Sequence = &issue.LastSeq
	}
	lostInWrite := false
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
			reason, err := a.S.autoReviewHolds(ctx, tx, row, model.CanonicalLogin(caller.Actor.ID))
			if err == nil && reason != "" {
				waitsAgain, err = reason, errAutoReviewWaits()
			}
			return err
		}
	}
	mutation.Keep = func(ctx context.Context, tx pgx.Tx, effect *goingplan.Effect, status int) error {
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return err
		}
		current, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil && refused.Code == agentwire.CodeSignInUnavailable {
			return identity.ErrSignInUnavailable
		}
		if refused != nil {
			return refused
		}
		if err := a.S.confirmGoingApproval(ctx, tx, request.Run, plan.Number, current.Actor.ID); err != nil {
			return err
		}
		reader, err := a.S.GoingPlanReader(ctx, tx, current.Actor)
		if err != nil {
			return err
		}
		if err := goingplan.CheckVisibility(ctx, reader.Lookups, row); err != nil {
			return err
		}
		if worded {
			if lostInWrite, err = reader.hidesWordsOf(ctx, request.Run); err != nil {
				return err
			}
			if lostInWrite {
				return goingAgentRefusal(agentwire.CodeRowSkipped, goingRowWordsLost)
			}
		}
		if autoReviewed {
			storing.Lock()
			ids := slices.Clone(stored)
			storing.Unlock()
			reason, err := a.S.autoReviewWritten(ctx, tx, row, model.CanonicalLogin(caller.Actor.ID), ids)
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
		landing.Answer = goingLandedAnswer(status, effect)
		landing.Effect = effect
		return goingplan.KeepLanding(ctx, tx, request.Run, landing, "done")
	}
	writing, written := goingWriteTime(WithoutAuthTime(writeCtx), try)
	defer written()
	answer, wait := a.S.ServeGoingWrite(writing, caller, calls[0], mutation)
	if wait > 0 {
		if !a.Plans {
			*busy = wait
			return none, nil
		}
	}
	if lostInWrite {
		return skip(goingRowWordsLost)
	}
	if waitsAgain != "" {
		return none, a.autoReviewWaitsAgain(ctx, request, *plan, row.Number, waitsAgain)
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
	code := GoingAnswerCode(answer)
	if answer.Status == http.StatusConflict && code == apicode.IssueChanged.Name() {
		reader, err := a.S.GoingPlanReader(ctx, guard, caller.Actor)
		if err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		fresh, err := reader.Observe(ctx, row.Change())
		if err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, a.refreshGoingRow(ctx, request, *plan, row.Number, fresh)
	}
	if answer.Status < 400 {
		return none, goingAgentRefusal(agentwire.CodeCallFailed, "the canonical route did not record the row's outcome")
	}
	named := code != "" && code != apicode.InternalError.Name()
	refusedAs := func(agentCode string) (agentwire.CallAnswer, *agentwire.Error) {
		return none, &agentwire.Error{Code: agentCode, Message: GoingAnswerMessage(answer), Reason: code}
	}
	switch {
	case code == apicode.SigninUnavailable.Name():
		return refusedAs(agentwire.CodeSignInUnavailable)
	case !try.final && named && (answer.Status >= 500 || GoingPassingCodes[code]):
		return refusedAs(agentwire.CodeCallFailed)
	case !try.final && answer.Status >= 500:
		return none, goingAgentRefusal(agentwire.CodeCallFailed, "the canonical route did not record the row's outcome")
	}
	told := GoingAnswerMessage(answer)
	if !named && answer.Status >= 500 {
		code, told = apicode.InternalError.Name(), goingRowUnwrittenWords
		if try.named != nil {
			code, told = try.named.Reason, try.named.Message
		}
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: goingRowRefusal(code, told), ContentType: "application/json"}
	kept, err := a.finishGoingCall(ctx, request, landing, "failed")
	if err != nil {
		return none, goingWorkerError(agentwire.CallCall, request.Run, err)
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

var GoingPassingCodes = map[string]bool{
	apicode.ClaimContended.Name():  true,
	apicode.DocNewerContent.Name(): true,
	apicode.EditQueueFull.Name():   true,
	apicode.ParentContended.Name(): true,
	apicode.RankContended.Name():   true,
	apicode.RouteChanged.Name():    true,
}

func GoingAnswerCode(answer agentwire.CallAnswer) string {
	decoder := json.NewDecoder(bytes.NewReader(answer.Body))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return ""
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return ""
		}
		if key == "code" {
			value, _ := decoder.Token()
			code, _ := value.(string)
			return code
		}
		if decoder.Decode(new(json.RawMessage)) != nil {
			return ""
		}
	}
	return ""
}

func GoingAnswerMessage(answer agentwire.CallAnswer) string {
	var told struct{ Error string }
	if json.Unmarshal(answer.Body, &told) != nil || told.Error == "" {
		return goingRowRefusedWords
	}
	return told.Error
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

func (a *AgentListener) finishGoingCall(ctx context.Context, req agentwire.CallRequest, landing goingplan.Landing, state string) (agentwire.CallAnswer, error) {
	var none agentwire.CallAnswer
	tx, err := a.S.Begin(ctx)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, req.Run, req.LeaseToken); errors.Is(err, pgx.ErrNoRows) {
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
	if _, refusal := a.authorizeCallOn(ctx, tx, req, true); refusal != nil {
		return none, refusal
	}
	lease, err := goingrun.ReadLease(ctx, tx, req.Run, req.LeaseToken)
	if err != nil {
		return none, err
	}
	if err := a.S.confirmGoingApproval(ctx, tx, req.Run, landing.Plan, lease.Login); err != nil {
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
	if err := goingplan.KeepLanding(ctx, tx, req.Run, landing, state); err != nil {
		return none, err
	}
	return landing.Answer, tx.Commit(ctx)
}

func (a *AgentListener) refreshGoingRow(ctx context.Context, req agentwire.CallRequest, plan goingplan.Plan, index int, before goingplan.Observation) *agentwire.Error {
	tx, err := a.S.Begin(ctx)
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

func (s *Server) confirmGoingApproval(ctx context.Context, q Queryer, run string, plan int, login string) error {
	approval, err := readGoingApproval(ctx, q, run, plan, login, nil)
	if err != nil || approval.Kind != GoingGrantSignIn {
		return err
	}
	err = s.GoingSignInStands(ctx, q, approval, true, CurrentGoingMembership)
	if GoingApprovalDenied(err) {
		return Errorf(apicode.GoingPlanChanged, "your sign-in ended")
	}
	return err
}

func goingRowCheckRefusal(run, reason string, err error) *agentwire.Error {
	var typed *apicode.Refused
	switch {
	case errors.Is(err, identity.ErrSignInUnavailable):
		return goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the reviewer's sign-in")
	case GoingApprovalDenied(err), errors.As(err, &typed) && typed.Code.Status() < http.StatusInternalServerError:
		return goingAgentRefusal(agentwire.CodeWriteNotApproved, "%s", reason)
	default:
		return goingWorkerError(agentwire.CallCall, run, err)
	}
}

func GoingApprovalDenied(err error) bool {
	var ended GoingGrantEnded
	var refused goingplan.Refusal
	return errors.As(err, &ended) || errors.As(err, &refused) ||
		errors.Is(err, errGoingMutation) || errors.Is(err, pgx.ErrNoRows)
}

func (s *Server) renewGoingApproval(ctx context.Context, run string, plan int, login string, row *int) error {
	pool := s.Deps.Store.Pool
	approval, err := readGoingApproval(ctx, pool, run, plan, login, row)
	if row != nil && errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || approval.Kind != GoingGrantSignIn {
		return err
	}
	return s.GoingSignInStands(ctx, pool, approval, true, refreshGoingMembership)
}

func readGoingApproval(ctx context.Context, q Queryer, run string, plan int, login string, pendingRow *int) (GoingGrant, error) {
	approval := GoingGrant{Login: model.CanonicalLogin(login)}
	var kind *string
	err := q.QueryRow(ctx, `select p.approver_kind, p.approver_generation, p.approver_expires_at
		from going_plans p where p.run_id = $1::uuid and p.plan = $2
		and ($3::int is null or (p.state = 'approved' and exists (
			select 1 from going_plan_rows r where r.run_id = p.run_id and r.plan = p.plan
			and r.row = $3 and r.state = 'approved'
		)))`, run, plan, pendingRow).Scan(&kind, &approval.Generation, &approval.Expires)
	if err != nil {
		return GoingGrant{}, err
	}
	if kind == nil {
		return GoingGrant{}, errGoingMutation
	}
	approval.Kind = *kind
	return approval, nil
}

func (s *Server) ServeGoingWrite(ctx context.Context, caller ResolvedCaller, call goingplan.Call, mutation *GoingRouteMutation) (agentwire.CallAnswer, time.Duration) {
	return s.sendGoingWrite(withGoingMutation(ctx, mutation), caller, call, nil)
}

func (s *Server) ServeGoingReversal(ctx context.Context, caller ResolvedCaller, call goingplan.Call, mutation *GoingRouteMutation) (agentwire.CallAnswer, error) {
	for {
		answer, busy := s.ServeGoingWrite(ctx, caller, call, mutation)
		if busy == 0 {
			return answer, nil
		}
		if err := s.Clock().Sleep(ctx, busy); err != nil {
			return answer, err
		}
	}
}

func (a *AgentListener) savedGoingWrite(ctx context.Context, run string, step int) (bool, error) {
	var found bool
	err := a.S.Deps.Store.Pool.QueryRow(ctx, `select exists(select from going_plan_landings where run_id = $1::uuid and step = $2)`, run, step).Scan(&found)
	return found, err
}

var errGoingMutation = errors.New("the canonical route did not match the prepared command change")
