package going

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func GoingWriteRoute(method, pattern string) bool {
	return GoingWriteRoutes[[2]string{method, pattern}]
}

func (s *Server) serializeGoingWrites(ctx context.Context, id string) (pgx.Tx, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if err := awaitGoingWrites(ctx, tx, id); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	if err := store.AllowIdle(ctx, tx, GoingCallTime); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func awaitGoingWrites(ctx context.Context, tx pgx.Tx, id string) error {
	var held bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, id).Scan(&held); err != nil || held {
		return err
	}
	store.YieldTurnPlace(ctx)
	return LockGoingWrites(ctx, tx, id)
}

func LockGoingWrites(ctx context.Context, tx pgx.Tx, id string) error {
	return store.LockAdvisory(ctx, tx, store.AdvisoryLock{Key: `hashtextextended('going_plan_writes:' || $1, 0)`, Arg: id})
}

var goingWriteTools, GoingWriteRoutes = func() (map[string]bool, map[[2]string]bool) {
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

func (a *AgentListener) pendingGoingRows(ctx context.Context, caller core.ResolvedCaller, run string) ([]agentwire.PlanRun, error) {
	pool := a.S.Deps.Store.Pool
	plan, err := goingplan.PlanOf(ctx, pool, run, model.CanonicalLogin(caller.Actor.ID))
	if err != nil || plan == nil || plan.State != "approved" {
		return nil, err
	}
	if err := Of(a.S).renewGoingApproval(ctx, run, plan.Number, caller.Actor.ID, nil); err != nil {
		return nil, err
	}
	reader, err := Of(a.S).GoingPlanReader(ctx, pool, caller.Actor)
	if err != nil {
		return nil, err
	}
	var rows []agentwire.PlanRun
	for _, row := range plan.Rows {
		if row.State != "approved" {
			continue
		}
		if err := goingplan.CheckVisibility(ctx, reader.Lookups, row); err != nil {
			return nil, err
		}
		rows = append(rows, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number}, Tool: row.Tool, Arguments: row.Arguments})
	}
	return rows, nil
}

func (a *AgentListener) callApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted core.ResolvedCaller, final bool) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	leave, err := a.rows.enter(ctx, request.Run)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer leave()
	ctx, end := store.WithTurnCall(ctx)
	defer end()
	for {
		var retry goingRetry
		answer, err := WithClaimHolders(ctx, a.S, func(ctx context.Context, holders map[string]PlanHolder) (agentwire.CallAnswer, error) {
			return a.tryApprovedRow(ctx, request, admitted, final, holders, &retry)
		}, ErrPlanClaimContended)
		if !retry.due {
			store.YieldTurnPlace(ctx)
		}
		if err != nil {
			return agentwire.CallAnswer{}, a.planCallRefusal(request.Run, err)
		}
		if !retry.due || a.triesRowOnce {
			return answer, nil
		}
		if err := retry.wait(ctx, a.S.Clock()); err != nil {
			return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
}

type goingRetry struct {
	due   bool
	pause time.Duration
}

func (r goingRetry) wait(ctx context.Context, clock clock.Clock) error {
	if r.pause == 0 {
		return ctx.Err()
	}
	return clock.Sleep(ctx, r.pause)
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

func (a *AgentListener) tryApprovedRow(ctx context.Context, request agentwire.CallRequest, admitted core.ResolvedCaller, final bool, holders map[string]PlanHolder, again *goingRetry) (agentwire.CallAnswer, error) {
	var none agentwire.CallAnswer
	denied := func(reason string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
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
	guard, err := Of(a.S).serializeGoingWrites(ctx, request.Run)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	defer guard.Rollback(ctx)
	caller, refused := a.authorizeCallOn(ctx, guard, request, false)
	if refused != nil {
		return none, refused
	}
	plan, err := goingplan.PlanOf(ctx, guard, request.Run, model.CanonicalLogin(caller.Actor.ID))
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
	backend, err := Of(a.S).GoingPlanBackend(ctx, guard, caller.Actor)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if err := goingplan.CheckVisibility(ctx, backend.Lookups, row); err != nil {
		return unless(err, "the row's target is no longer available")
	}
	landings, err := goingplan.Landings(ctx, guard, request.Run)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	created := make(map[int]string)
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
			return backend.landedAnswer(l.Answer), nil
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
	if err := Of(a.S).confirmGoingApproval(ctx, guard, request.Run, plan.Number, caller.Actor.ID); err != nil {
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
		if err := a.finishGoingCall(ctx, request, landing, "skipped"); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, GoingAgentRefusal(apicode.AgentRowSkipped, "%s", why)
	}
	for _, need := range row.Needs {
		switch plan.Rows[need].State {
		case "failed", "skipped":
			return skip(fmt.Sprintf("Change %d was not made, and this one needs it.", need+1))
		case "done":
		default:
			return denied("a required earlier row has not run")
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
		var refused goingplan.Refusal
		if row.Class == goingtools.DocumentEdit && errors.As(err, &refused) {
			return denied(refused.Error())
		}
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if !goingplan.SameSinceShown(row, before, *plan, landings) {
		return none, a.refreshGoingRow(ctx, request, backend.viewer, *plan, row.Number, before)
	}
	backend.Holders = holders
	if err := backend.Authorize(ctx, resolved.Change(), plan.Rows[:row.Number]); err != nil {
		return unless(err, "the run's person can no longer make this change")
	}
	if len(backend.Unjudged) != 0 {
		return none, PlanClaimsUnjudged{Claims: backend.Unjudged}
	}
	calls, err := goingplan.Translate(ctx, backend.Lookups, resolved)
	if err != nil {
		return unless(err, "the approved row no longer translates to one route")
	}
	if len(calls) != 1 {
		return denied("the approved row no longer translates to one route")
	}
	mutation := &core.GoingRouteMutation{Item: row.Item, Fields: row.Fields, Session: backend.Lookups.SessionID, Made: slices.Collect(maps.Values(created))}
	if row.Class == goingtools.Link {
		var shown struct{ Following bool }
		if err := json.Unmarshal(before.Before, &shown); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		mutation.Following = &shown.Following
	} else if row.Class == goingtools.DocumentEdit {
		var base core.GoingDocumentBase
		if err := json.Unmarshal(row.Before, &base); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if base.Token == "" || base.Version <= 0 {
			return denied("the approved row has no guarded document version")
		}
		mutation.Document = &base
		mutation.DocumentIssue = row.Issue
	} else if row.Issue != "" {
		issue, err := backend.IssueForAPI(ctx, row.Item)
		if err != nil {
			return unless(err, "the issue is no longer available")
		}
		mutation.Sequence = &issue.LastSeq
	}
	mutation.Keep = func(ctx context.Context, tx pgx.Tx, kept core.GoingKept) error {
		if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
			return err
		}
		current, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused.HasCode(apicode.AgentSignInUnavailable) {
			return identity.ErrSignInUnavailable
		}
		if refused != nil {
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
	routed := issuekit.WithHeldJudgement(core.WithoutAuthTime(ctx), holders[row.Item].judged)
	answer, code, retry := Of(a.S).ServeGoingWrite(routed, caller, calls[0], mutation)
	if retry.due {
		*again = retry
		if !a.triesRowOnce {
			return none, nil
		}
	}
	landings, err = goingplan.Landings(ctx, guard, request.Run)
	if err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	for _, l := range landings {
		if l.Plan == landing.Plan && l.Row == landing.Row {
			return l.Answer, nil
		}
	}
	documentConflict := row.Class == goingtools.DocumentEdit &&
		(code == apicode.PreconditionFailed || code == apicode.EditLostToConcurrentChange)
	if answer.Status == http.StatusConflict && (code == apicode.IssueChanged || documentConflict) {
		reader, err := Of(a.S).GoingPlanReader(ctx, guard, caller.Actor)
		if err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		fresh, err := reader.Observe(ctx, row.Change())
		var refused goingplan.Refusal
		switch {
		case err == nil && (!documentConflict || !goingplan.SameBefore(row.Observation, fresh)):
			return none, a.refreshGoingRow(ctx, request, reader.viewer, *plan, row.Number, fresh)
		case err != nil && (!documentConflict || !errors.As(err, &refused)):
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	if answer.Status < 400 {
		return none, GoingAgentRefusal(apicode.AgentCallFailed, "the canonical route did not record the row's outcome")
	}
	if code == apicode.SigninUnavailable {
		return none, GoingAgentRefusal(apicode.AgentSignInUnavailable, "the server could not confirm the reviewer's sign-in")
	}
	if !final && answer.Status >= 500 {
		return none, GoingAgentRefusal(apicode.AgentCallFailed, "the canonical route did not record the row's outcome")
	}
	if !final && goingPassingCodes[code] {
		return none, GoingAgentRefusal(apicode.AgentCallFailed, "the canonical route answered %s, which passes by itself", code.Name())
	}
	if code.IsZero() {
		code = apicode.AgentCallFailed
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: apirefusal.AgentBody(code, GoingAnswerMessage(code, answer)), ContentType: "application/json"}
	if err := a.finishGoingCall(ctx, request, landing, "failed"); err != nil {
		return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return landing.Answer, nil
}

var goingPassingCodes = map[apicode.Code]bool{
	apicode.ClaimContended:  true,
	apicode.DocNewerContent: true,
	apicode.EditQueueFull:   true,
	apicode.ParentContended: true,
	apicode.RankContended:   true,
	apicode.RouteChanged:    true,
}

func GoingAnswerMessage(code apicode.Code, answer agentwire.CallAnswer) string {
	switch {
	case slices.Contains(core.HolderRefusals, code):
		return core.HeldByAnotherWords
	case code == apicode.EnvoyUnavailable:
		return goingRowRefusedWords
	}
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

func (a *AgentListener) finishGoingCall(ctx context.Context, req agentwire.CallRequest, landing goingplan.Landing, state string) error {
	tx, err := a.S.Begin(ctx)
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
	if err := Of(a.S).confirmGoingApproval(ctx, tx, req.Run, landing.Plan, lease.Login); err != nil {
		return err
	}
	if err := goingplan.KeepLanding(ctx, tx, req.Run, landing, state); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
	approval, err := readGoingApproval(ctx, q, run, plan, login, nil)
	if err != nil || approval.Kind != core.GoingGrantSignIn {
		return err
	}
	err = s.GoingSignInStands(ctx, q, approval, true, CurrentGoingMembership)
	if goingApprovalDenied(err) {
		return core.Errorf(apicode.GoingPlanChanged, "your sign-in ended")
	}
	return err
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

func (s *Server) ServeGoingWrite(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, mutation *core.GoingRouteMutation) (agentwire.CallAnswer, apicode.Code, goingRetry) {
	ctx = withGoingCaller(ctx, caller)
	ctx = withGoingMutation(ctx, mutation)
	ctx = store.WithTurnWait(ctx, cmp.Or(s.GoingTurnLimit, goingTurnWait))
	r, err := http.NewRequestWithContext(ctx, call.Method, s.Deps.Origins.Canonical()+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		var none apicode.Code
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}, none, goingRetry{}
	}
	if len(call.Body) != 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	out := &goingAgentResponse{header: make(http.Header), limit: agentwire.CallBodyLimit}
	s.GoingWrites.ServeHTTP(out, r)
	answer := agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}
	if answer.Status != http.StatusTooManyRequests || out.code != apicode.EditQueueFull {
		return answer, out.code, goingRetry{}
	}
	if store.KeepsTurnPlace(ctx) {
		return answer, out.code, goingRetry{due: true}
	}
	seconds, _ := strconv.Atoi(out.header.Get("Retry-After"))
	return answer, out.code, goingRetry{due: true, pause: time.Duration(max(seconds, 1)) * time.Second}
}

func (s *Server) ServeGoingReversal(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, mutation *core.GoingRouteMutation) (agentwire.CallAnswer, apicode.Code, error) {
	ctx, end := store.WithTurnCall(ctx)
	defer end()
	for {
		answer, code, retry := s.ServeGoingWrite(ctx, caller, call, mutation)
		if !retry.due {
			return answer, code, nil
		}
		if err := retry.wait(ctx, s.Clock()); err != nil {
			return answer, code, err
		}
	}
}

func (a *AgentListener) savedGoingWrite(ctx context.Context, run string, step int) (bool, error) {
	var found bool
	err := a.S.Deps.Store.Pool.QueryRow(ctx, `select exists(select from going_plan_landings where run_id = $1::uuid and step = $2)`, run, step).Scan(&found)
	return found, err
}
