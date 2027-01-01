package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/httpoutage"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const goingRowUnknownWords = "Dispatch lost the answer while it wrote this change, so the change may have been made. Check before you ask for it again."

type goingWriteKey struct{}

type goingWriteCheck struct{ atCommit store.BeforeCommit }

// GoingWriteCheck reports whether ctx is that of a write the command bar sends through GoingWrites,
// which carries no credential of its own, and gives the check its sender handed over. The write takes
// the check on its own transaction just before it commits, since the credential it stands on can end
// while it waits for a lock. A sender that handed over none gives nil, and such a write is refused.
func GoingWriteCheck(ctx context.Context) (atCommit store.BeforeCommit, sent bool) {
	held, sent := ctx.Value(goingWriteKey{}).(goingWriteCheck)
	return held.atCommit, sent
}

func (s *Server) goingGrantAtCommit(run string) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		ctx = store.WithOwnerRules(ctx, "check a command-bar run's grant at the commit of its write", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
		grant, err := ReadGoingGrant(ctx, tx, run, true)
		if err == nil {
			switch grant.Kind {
			case GoingGrantSignIn:
				err = s.GoingSignInStands(ctx, tx, grant, false, membershipNotEnded)
			case goingGrantIAP:
				err = s.goingMembershipStands(ctx, tx, grant.Login, membershipNotEnded)
			case goingGrantToken:
				_, err = s.goingTokenCaller(ctx, tx, grant, run, goingShareLock(true))
			}
		}
		if GoingApprovalDenied(err) {
			return Errorf(apicode.GoingPlanChanged, "your sign-in ended")
		}
		return err
	}
}

func (s *Server) goingApprovalAtCommit(run string, plan int, login string) store.BeforeCommit {
	grantStands := s.goingGrantAtCommit(run)
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := s.goingApprovalStands(ctx, tx, run, plan, login, false, membershipNotEnded); err != nil {
			return err
		}
		return grantStands(ctx, tx)
	}
}

func goingDispatchWrite(tool string, arguments json.RawMessage) bool {
	if tool != agentwire.ToolDispatch {
		return false
	}
	call, err := goingapi.ParseCall(arguments)
	return err != nil || call.Method != http.MethodGet
}

// ServeGoingCall sends a row's call through the canonical route under key. A keyed route keeps a
// refusal under its key and answers it again to a call under that key, and such a refusal wrote
// nothing, so past a refusal the key replays the call goes again under the next key, as an Undo
// does (ServeGoingCallReversal).
func (s *Server) ServeGoingCall(ctx context.Context, caller ResolvedCaller, call goingplan.Call, key string, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, time.Duration) {
	for attempt := 0; ; attempt++ {
		header := http.Header{}
		if call.Keyed {
			header.Set(contracts.IdempotencyKeyHeader, goingAttemptKey(key, attempt))
		}
		answer, code, got := s.serveGoingWrite(ctx, caller, call, header, atCommit)
		if !call.Keyed || attempt+1 == goingAttemptKeys || !goingReplayedRefusal(answer, code, got) {
			return answer, code, goingQueueWait(answer, code, got)
		}
	}
}

func goingReplayedRefusal(answer agentwire.CallAnswer, code apicode.Code, header http.Header) bool {
	return answer.Status >= http.StatusBadRequest && answer.Status < http.StatusInternalServerError &&
		header.Get(contracts.IdempotencyReplayedHeader) != "" &&
		code != apicode.KeyInFlight && code != apicode.KeyCommitted && code != apicode.AnswerNotKept
}

const (
	goingReversalRetries = 3
	goingAttemptKeys     = 256
)

// ServeGoingCallReversal sends a row's Undo through the canonical route, as ServeGoingCall sends
// the row, and reports whether the route's refusal is one a later Undo can pass
// (GoingRefusalPasses). Such a refusal wrote nothing, and a keyed route keeps it under its key, so
// the Undo goes again under the next key: at once past a refusal the key replays, and after the
// Retry-After the route answers, a few times, past one it answers now.
func (s *Server) ServeGoingCallReversal(ctx context.Context, caller ResolvedCaller, call goingplan.Call, key string, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, bool, error) {
	retries := 0
	for attempt := 0; attempt < goingAttemptKeys; {
		header := http.Header{}
		if call.Keyed {
			header.Set(contracts.IdempotencyKeyHeader, goingAttemptKey(key, attempt))
		}
		answer, code, got := s.serveGoingWrite(ctx, caller, call, header, atCommit)
		if busy := goingQueueWait(answer, code, got); busy > 0 {
			if err := s.Clock().Sleep(ctx, busy); err != nil {
				return answer, code, false, err
			}
			continue
		}
		passes := GoingRefusalPasses(answer.Status, got)
		if !passes || answer.Cut || httpoutage.Is(answer.Status) || code == apicode.KeyInFlight || code == apicode.KeyCommitted {
			return answer, code, passes, nil
		}
		attempt++
		wait := goingRetryAfter(got)
		switch {
		case got.Get(contracts.IdempotencyReplayedHeader) != "":
		case wait > 0 && retries < goingReversalRetries:
			retries++
			if err := s.Clock().Sleep(ctx, wait); err != nil {
				return answer, code, true, err
			}
		default:
			return answer, code, true, nil
		}
	}
	var none apicode.Code
	return agentwire.CallAnswer{}, none, false, fmt.Errorf("the Undo was refused under %d request keys", goingAttemptKeys)
}

func goingAttemptKey(key string, attempt int) string {
	if attempt == 0 {
		return key
	}
	return key + "." + strconv.Itoa(attempt)
}

// GoingRefusalPasses says whether a route's refusal leaves the same request able to pass later:
// the route answers Retry-After, the time after which it may pass; it answers an outage
// (httpoutage.Is); or it answers 409 Conflict, a conflict with the state its target stands in now,
// which a later state can resolve (RFC 9110, section 15.5.10). Any other refusal is final: the
// request is malformed or too large, the caller may not make it, or its target is gone. Its code
// does not decide this.
func GoingRefusalPasses(status int, header http.Header) bool {
	return status >= http.StatusBadRequest &&
		(header.Get("Retry-After") != "" || httpoutage.Is(status) || status == http.StatusConflict)
}

func goingRetryAfter(header http.Header) time.Duration {
	seconds, err := strconv.Atoi(header.Get("Retry-After"))
	if err != nil {
		return 0
	}
	return time.Duration(max(seconds, 1)) * time.Second
}

func goingQueueWait(answer agentwire.CallAnswer, code apicode.Code, header http.Header) time.Duration {
	if answer.Status != http.StatusTooManyRequests || code != apicode.EditQueueFull {
		return 0
	}
	return max(goingRetryAfter(header), time.Second)
}

func (s *Server) sendGoingWrite(ctx context.Context, caller ResolvedCaller, call goingplan.Call, header http.Header, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, time.Duration) {
	answer, code, got := s.serveGoingWrite(ctx, caller, call, header, atCommit)
	return answer, code, goingQueueWait(answer, code, got)
}

func (s *Server) serveGoingWrite(ctx context.Context, caller ResolvedCaller, call goingplan.Call, header http.Header, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, http.Header) {
	ctx = withGoingCaller(context.WithValue(context.WithValue(ctx, RequestViewerKey{}, nil), goingWriteKey{}, goingWriteCheck{atCommit}), caller)
	ctx = store.WithTurnWait(ctx, cmp.Or(s.GoingTurnLimit, goingTurnWait))
	r, err := http.NewRequestWithContext(ctx, call.Method, s.Deps.Origins.Canonical()+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		var none apicode.Code
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}, none, http.Header{}
	}
	for name, values := range header {
		r.Header[name] = values
	}
	if call.IfMatch != "" {
		r.Header.Set("If-Match", call.IfMatch)
	}
	if len(call.Body) != 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	out := &goingAgentResponse{header: make(http.Header)}
	s.GoingWrites.ServeHTTP(out, r)
	return agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}, out.code, out.header
}

func (a *AgentListener) carryOutCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller ResolvedCaller,
	try goingTry,
	plan int,
	row goingplan.Row,
	call goingplan.Call,
	lookups goingplan.Lookups,
	busy *time.Duration,
	guard *goingWordsGuard,
) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	var none agentwire.CallAnswer
	landing := goingplan.Landing{Plan: plan, Row: row.Number, Step: request.Step, Call: request.Call}
	if !call.Keyed {
		if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.MarkSent); err != nil {
			return none, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	serving := ctx
	if guard != nil {
		serving = store.WithBeforeCommit(ctx, guard.check)
	}
	answer, code, wait := a.S.ServeGoingCall(serving, caller, call, goingplan.CallKey(request.Run, plan, row), a.S.goingApprovalAtCommit(request.Run, plan, caller.Actor.ID))
	if guard != nil && guard.lost.Load() {
		if guard.passed.Load() {
			return a.finishUnknownCall(ctx, request, landing)
		}
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		landing.Answer = agentwire.CallAnswer{Status: http.StatusFailedDependency, Body: apirefusal.AgentBody(apicode.AgentRowSkipped, goingRowWordsLost)}
		if _, err := a.finishGoingCall(ctx, request, landing, "skipped"); err != nil {
			return none, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, GoingAgentRefusal(apicode.AgentRowSkipped, "%s", goingRowWordsLost)
	}
	if wait > 0 && !a.Plans {
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		*busy = wait
		return none, nil
	}
	named := !code.IsZero() && code != apicode.InternalError
	retry := func(agentCode apicode.Code, message string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		return none, apirefusal.AgentError(agentCode, message, code.Name())
	}
	switch {
	case answer.Status >= 200 && answer.Status < 300 && goingplan.CallChangedNothing(lookups, row, answer.Body):
		landing.Answer = goingUnchangedAnswer(answer.Status)
		return a.keepCallLanding(ctx, request, landing, "done")
	case answer.Status >= 200 && answer.Status < 300:
		effect, err := goingplan.CallEffect(lookups, row, answer.Status, answer.Body)
		if err != nil {
			a.S.Log().Warn("dispatch: a landed call's effect could not be read", "run", request.Run, "error", err)
			landing.Answer = goingUndoLostAnswer(answer)
			return a.keepCallLanding(ctx, request, landing, "done")
		}
		landing.Answer, landing.Effect = goingCallAnswer(answer.Status, effect), effect
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == apicode.KeyCommitted || code == apicode.AnswerNotKept:
		landing.Answer = goingCallAnswer(http.StatusOK, nil)
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == apicode.KeyInFlight && try.final:
		return a.finishUnknownCall(ctx, request, landing)
	case code == apicode.SigninUnavailable:
		return retry(apicode.AgentSignInUnavailable, goingRouteWords(answer))
	case !try.final && (code == apicode.KeyInFlight || named && (answer.Status >= 500 || GoingPassingCodes[code])):
		return retry(apicode.AgentCallFailed, goingRouteWords(answer))
	case !named && answer.Status >= 500 && !call.Keyed:
		return a.finishUnknownCall(ctx, request, landing)
	case !named && answer.Status >= 500 && !try.final:
		return retry(apicode.AgentCallFailed, "the canonical route did not record the row's outcome")
	}
	told := GoingAnswerMessage(code, answer)
	switch {
	case call.IfMatch != "" && code == apicode.PreconditionFailed:
		told = goingRowMovedWords
	case code == apicode.DocumentVersionMoved:
		told = goingDocumentMovedWords
	}
	if !named && answer.Status >= 500 {
		code, told = try.refusal()
	}
	if code.IsZero() {
		code = apicode.AgentCallFailed
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: apirefusal.AgentBody(code, told), ContentType: "application/json"}
	return a.keepCallLanding(ctx, request, landing, "failed")
}

type goingWordsGuard struct {
	check        store.BeforeCommit
	lost, passed atomic.Bool
}

func (a *AgentListener) goingWordsGuard(reader model.Actor, run string) *goingWordsGuard {
	guard := &goingWordsGuard{}
	guard.check = func(ctx context.Context, tx pgx.Tx) error {
		backend, err := a.S.GoingPlanReader(ctx, tx, reader)
		if err != nil {
			return err
		}
		return guard.lostIn(ctx, backend, run)
	}
	return guard
}

func (g *goingWordsGuard) lostIn(ctx context.Context, backend *PlanBackend, run string) error {
	lost, err := backend.hidesWordsOf(ctx, run)
	switch {
	case err != nil:
		return err
	case lost:
		g.lost.Store(true)
		return Errorf(apicode.GoingPlanChanged, "%s", goingRowWordsLost)
	}
	g.passed.Store(true)
	return nil
}

func (a *AgentListener) finishUnknownCall(ctx context.Context, request agentwire.CallRequest, landing goingplan.Landing) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	landing.Answer = agentwire.CallAnswer{Status: http.StatusAccepted, ContentType: "application/json",
		Body: apirefusal.AgentBody(apicode.AgentCallUnknown, goingRowUnknownWords)}
	return a.keepCallLanding(ctx, request, landing, "unknown")
}

func (a *AgentListener) keepCallLanding(ctx context.Context, request agentwire.CallRequest, landing goingplan.Landing, state string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	kept, err := a.finishGoingCall(ctx, request, landing, state)
	if err != nil {
		return agentwire.CallAnswer{}, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return kept, nil
}

func (a *AgentListener) markGoingCall(
	ctx context.Context,
	request agentwire.CallRequest,
	plan, row int,
	mark func(context.Context, pgx.Tx, string, int, int) error,
) error {
	tx, err := a.S.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken); err != nil {
		return err
	}
	if err := mark(ctx, tx, request.Run, plan, row); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func goingCallAnswer(status int, effect *goingplan.Effect) agentwire.CallAnswer {
	answer := agentwire.CallAnswer{Status: status, ContentType: "application/json"}
	if status == http.StatusNoContent {
		return answer
	}
	body := map[string]string{}
	if effect != nil && effect.Kind == "made" {
		body["id"] = effect.Item
	}
	answer.Body, _ = json.Marshal(body)
	return answer
}

var goingUndoTooLargeWords = fmt.Sprintf("Dispatch made this change but cannot undo it: its answer was longer than the %d MiB Dispatch reads, so Dispatch did not get the way to put it back.", agentwire.CallBodyLimit>>20)

const goingUndoUnreadWords = "Dispatch made this change but cannot undo it: Dispatch could not read from its answer the way to put it back."

func goingUndoLostAnswer(answer agentwire.CallAnswer) agentwire.CallAnswer {
	words := goingUndoUnreadWords
	if answer.Cut {
		words = goingUndoTooLargeWords
	}
	body, _ := json.Marshal(map[string]string{"message": words})
	return agentwire.CallAnswer{Status: answer.Status, ContentType: "application/json", Body: body}
}

func goingCreatedRecords(plan int, landings []goingplan.Landing) map[int]string {
	created := make(map[int]string)
	for _, l := range landings {
		if l.Plan == plan && l.Effect != nil && (l.Effect.Kind == "create" || l.Effect.Kind == "made") {
			created[l.Row] = l.Effect.Item
		}
	}
	return created
}

func (s *Server) goingKeptCall(arguments json.RawMessage) bool {
	call, err := goingapi.ParseCall(arguments)
	if err != nil {
		return false
	}
	operation, _, err := s.GoingAPI.Resolve(call)
	return err == nil && operation.Kept != ""
}

func (a *AgentListener) goingRowSights(ctx context.Context, request agentwire.CallRequest) goingplan.Sights {
	sights := goingplan.Sights{}
	pool := a.S.Deps.Store.Pool
	caller, refused := a.authorizeCallOn(ctx, pool, request, false)
	if refused != nil {
		return sights
	}
	plan, err := goingplan.PlanOf(ctx, pool, request.Run, model.CanonicalLogin(caller.Actor.ID))
	if err != nil || plan == nil || plan.Number != request.Row.Plan || request.Row.Row < 0 || request.Row.Row >= len(plan.Rows) {
		return sights
	}
	landings, err := goingplan.Landings(ctx, pool, request.Run)
	if err != nil {
		return sights
	}
	backend, err := a.S.GoingPlanBackend(ctx, pool, caller.Actor)
	if err != nil {
		return sights
	}
	row := plan.Rows[request.Row.Row]
	rows := []goingplan.Row{row}
	if resolved, err := goingplan.ResolveCreates(row, goingCreatedRecords(plan.Number, landings)); err == nil {
		rows = append(rows, resolved)
	}
	sights.See(ctx, backend.Lookups, rows...)
	return sights
}
