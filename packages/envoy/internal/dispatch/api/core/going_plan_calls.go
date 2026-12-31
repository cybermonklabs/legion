package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const goingRowUnknownWords = "Dispatch lost the answer while it wrote this change, so the change may have been made. Check before you ask for it again."

type goingCallKey struct{}

func goingActs(ctx context.Context) bool {
	return GoingMutation(ctx) != nil || ctx.Value(goingCallKey{}) != nil
}

func goingDispatchWrite(tool string, arguments json.RawMessage) bool {
	if tool != agentwire.ToolDispatch {
		return false
	}
	call, err := goingapi.ParseCall(arguments)
	return err != nil || call.Method != http.MethodGet
}

func goingCallRequestKey(run string, plan int, row goingplan.Row) string {
	digest := sha256.Sum256(row.Arguments)
	return fmt.Sprintf("going.%s.%d.%d.%s", run, plan, row.Number, hex.EncodeToString(digest[:8]))
}

func (s *Server) ServeGoingCall(ctx context.Context, caller ResolvedCaller, call goingplan.Call, key string) (agentwire.CallAnswer, time.Duration) {
	ctx = context.WithValue(ctx, goingCallKey{}, true)
	header := http.Header{}
	if call.Keyed {
		header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return s.sendGoingWrite(ctx, caller, call, header)
}

func (s *Server) ServeGoingCallReversal(ctx context.Context, caller ResolvedCaller, call goingplan.Call, key string) (agentwire.CallAnswer, error) {
	for {
		answer, busy := s.ServeGoingCall(ctx, caller, call, key)
		if busy == 0 {
			return answer, nil
		}
		if err := s.Clock().Sleep(ctx, busy); err != nil {
			return answer, err
		}
	}
}

func (s *Server) sendGoingWrite(ctx context.Context, caller ResolvedCaller, call goingplan.Call, header http.Header) (agentwire.CallAnswer, time.Duration) {
	ctx = withGoingCaller(context.WithValue(ctx, RequestViewerKey{}, nil), caller)
	ctx = store.WithTurnWait(ctx, cmp.Or(s.GoingTurnLimit, goingTurnWait))
	r, err := http.NewRequestWithContext(ctx, call.Method, s.Deps.Origins.Canonical()+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}, 0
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
	answer := agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}
	if answer.Status != http.StatusTooManyRequests || GoingAnswerCode(answer) != apicode.EditQueueFull.Name() {
		return answer, 0
	}
	seconds, _ := strconv.Atoi(out.header.Get("Retry-After"))
	return answer, time.Duration(max(seconds, 1)) * time.Second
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
) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	landing := goingplan.Landing{Plan: plan, Row: row.Number, Step: request.Step, Call: request.Call}
	if !call.Keyed {
		if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.MarkSent); err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	answer, wait := a.S.ServeGoingCall(ctx, caller, call, goingCallRequestKey(request.Run, plan, row))
	if wait > 0 && !a.Plans {
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, goingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		*busy = wait
		return none, nil
	}
	code := GoingAnswerCode(answer)
	named := code != "" && code != apicode.InternalError.Name()
	retry := func(agentCode, message string) (agentwire.CallAnswer, *agentwire.Error) {
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, goingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		return none, &agentwire.Error{Code: agentCode, Message: message, Reason: code}
	}
	switch {
	case answer.Status >= 200 && answer.Status < 300:
		effect, err := goingplan.CallEffect(lookups, row, answer.Status, answer.Body)
		if err != nil {
			a.S.Log().Warn("dispatch: a landed call's effect could not be read", "run", request.Run, "error", err)
			landing.Answer = goingUndoLostAnswer(answer)
			return a.keepCallLanding(ctx, request, landing, "done")
		}
		landing.Answer, landing.Effect = goingCallAnswer(answer.Status, effect), effect
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == contracts.IdempotencyKeyCommitted || code == contracts.IdempotencyAnswerNotKept:
		landing.Answer = goingCallAnswer(http.StatusOK, nil)
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == contracts.IdempotencyKeyInFlight && try.final:
		return a.finishUnknownCall(ctx, request, landing)
	case code == apicode.SigninUnavailable.Name():
		return retry(agentwire.CodeSignInUnavailable, GoingAnswerMessage(answer))
	case !try.final && (code == contracts.IdempotencyKeyInFlight || named && (answer.Status >= 500 || GoingPassingCodes[code])):
		return retry(agentwire.CodeCallFailed, GoingAnswerMessage(answer))
	case !named && answer.Status >= 500 && !call.Keyed:
		return a.finishUnknownCall(ctx, request, landing)
	case !named && answer.Status >= 500 && !try.final:
		return retry(agentwire.CodeCallFailed, "the canonical route did not record the row's outcome")
	}
	told := GoingAnswerMessage(answer)
	if call.IfMatch != "" && code == apicode.PreconditionFailed.Name() {
		told = goingRowMovedWords
	}
	if !named && answer.Status >= 500 {
		code, told = apicode.InternalError.Name(), goingRowUnwrittenWords
		if try.named != nil {
			code, told = try.named.Reason, try.named.Message
		}
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: goingRowRefusal(code, told), ContentType: "application/json"}
	return a.keepCallLanding(ctx, request, landing, "failed")
}

func (a *AgentListener) finishUnknownCall(ctx context.Context, request agentwire.CallRequest, landing goingplan.Landing) (agentwire.CallAnswer, *agentwire.Error) {
	landing.Answer = agentwire.CallAnswer{Status: http.StatusAccepted, ContentType: "application/json",
		Body: goingRowRefusal(agentwire.CodeCallUnknown, goingRowUnknownWords)}
	return a.keepCallLanding(ctx, request, landing, "unknown")
}

func (a *AgentListener) keepCallLanding(ctx context.Context, request agentwire.CallRequest, landing goingplan.Landing, state string) (agentwire.CallAnswer, *agentwire.Error) {
	kept, err := a.finishGoingCall(ctx, request, landing, state)
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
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
