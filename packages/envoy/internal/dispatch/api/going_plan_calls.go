package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const goingRowUnknownWords = "Dispatch lost the answer while it wrote this change, so the change may have been made. Check before you ask for it again."

type goingCallKey struct{}

func goingActs(ctx context.Context) bool {
	return goingMutation(ctx) != nil || ctx.Value(goingCallKey{}) != nil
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

func (s *server) serveGoingCall(ctx context.Context, caller resolvedCaller, call goingplan.Call, key string) agentwire.CallAnswer {
	ctx = context.WithValue(ctx, goingCallKey{}, true)
	header := http.Header{}
	if call.Keyed {
		header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return s.sendGoingWrite(ctx, caller, call, header)
}

func (s *server) sendGoingWrite(ctx context.Context, caller resolvedCaller, call goingplan.Call, header http.Header) agentwire.CallAnswer {
	ctx = context.WithValue(context.WithValue(ctx, requestViewerKey{}, nil), resolvedCallerKey{}, caller)
	r, err := http.NewRequestWithContext(ctx, call.Method, s.deps.Origins.Canonical()+call.Path, bytes.NewReader(call.Body))
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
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
	s.goingWrites.ServeHTTP(out, r)
	return agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}
}

func (a *AgentListener) carryOutCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller resolvedCaller,
	try goingTry,
	plan int,
	row goingplan.Row,
	call goingplan.Call,
	lookups goingplan.Lookups,
) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	landing := goingplan.Landing{Plan: plan, Row: row.Number, Step: request.Step, Call: request.Call}
	if !call.Keyed {
		if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.MarkSent); err != nil {
			return none, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	answer := a.s.serveGoingCall(ctx, caller, call, goingCallRequestKey(request.Run, plan, row))
	code := goingAnswerCode(answer)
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
			a.s.log().Warn("dispatch: a landed call's effect could not be read", "run", request.Run, "error", err)
			effect = nil
		}
		landing.Answer, landing.Effect = goingCallAnswer(answer.Status, effect), effect
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == contracts.IdempotencyKeyCommitted || code == contracts.IdempotencyAnswerNotKept:
		landing.Answer = goingCallAnswer(http.StatusOK, nil)
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == contracts.IdempotencyKeyInFlight && try.final:
		return a.finishUnknownCall(ctx, request, landing)
	case code == apicode.SigninUnavailable.Name():
		return retry(agentwire.CodeSignInUnavailable, goingAnswerMessage(answer))
	case !try.final && (code == contracts.IdempotencyKeyInFlight || named && (answer.Status >= 500 || goingPassingCodes[code])):
		return retry(agentwire.CodeCallFailed, goingAnswerMessage(answer))
	case !named && answer.Status >= 500 && !call.Keyed:
		return a.finishUnknownCall(ctx, request, landing)
	case !named && answer.Status >= 500 && !try.final:
		return retry(agentwire.CodeCallFailed, "the canonical route did not record the row's outcome")
	}
	told := goingAnswerMessage(answer)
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
	tx, err := a.s.begin(ctx)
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

func goingCallEffect(effect *goingplan.Effect) bool {
	return effect != nil && (effect.Kind == "call" || effect.Kind == "made")
}

func (s *server) undoGoingCall(ctx context.Context, id string, person model.Actor, signIn goingGrant, l goingplan.Landing) (goingplan.UndoLine, bool, error) {
	line := goingplan.UndoLine{Plan: l.Plan, Row: l.Row, Fields: []goingplan.UndoField{}}
	effect := l.Effect
	if l.Reversal != nil {
		return *l.Reversal, true, nil
	}
	if effect.Undo == nil {
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: goingSentNotUndoneWords})
		}
		if len(line.Fields) == 0 {
			line.Fields = append(line.Fields, goingplan.UndoField{Message: goingSentNotUndoneWords})
		}
		return line, true, s.keepCallReversal(ctx, id, model.CanonicalLogin(person.ID), signIn, l, line)
	}
	reader, err := s.goingPlanReader(ctx, s.deps.Store.Pool, person)
	if err != nil {
		return line, false, err
	}
	stands, tag, err := goingplan.UndoStands(ctx, reader.lookups, effect)
	var hidden goingplan.Refusal
	switch {
	case errors.As(err, &hidden):
		return line, false, nil
	case err != nil:
		return line, false, err
	}
	login := model.CanonicalLogin(person.ID)
	if !stands {
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, keptGoingField(field, nil))
		}
		return line, true, s.keepCallReversal(ctx, id, login, signIn, l, line)
	}
	undo, err := json.Marshal(effect.Undo.Body)
	if effect.Undo.Body == nil {
		undo = nil
	}
	if err != nil {
		return line, false, err
	}
	call := goingplan.Call{Method: effect.Undo.Method, Path: effect.Undo.Path, Body: undo}
	if operation, values, err := s.goingAPI.Resolve(*effect.Undo); err == nil {
		call.Keyed = operation.Keyed
		if operation.Since.Match {
			_, pattern, _ := strings.Cut(operation.Since.Read, " ")
			if read, err := goingapi.Path(pattern, values); err != nil || read != effect.Read {
				return line, false, fmt.Errorf("the Undo of row %d takes If-Match from %s, a read the row did not check", l.Row, operation.Since.Read)
			}
			call.IfMatch = tag
		}
	}
	answer := s.serveGoingCall(ctx, goingBarCaller(person, true, id), call, fmt.Sprintf("going.%s.undo.%d.%d", id, l.Plan, l.Row))
	code := goingAnswerCode(answer)
	switch {
	case answer.Status >= 200 && answer.Status < 300, code == contracts.IdempotencyKeyCommitted, code == contracts.IdempotencyAnswerNotKept:
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, undoneGoingField(field))
		}
	case httpoutage.Is(answer.Status) || answer.Status >= 500 || answer.Cut || code == contracts.IdempotencyKeyInFlight || goingPassingCodes[code]:
		return line, false, fmt.Errorf("the write route did not reverse row %d (HTTP %d %s)", l.Row, answer.Status, code)
	case call.IfMatch != "" && code == apicode.PreconditionFailed.Name():
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, keptGoingField(field, nil))
		}
	case goingUndoRefusalPasses(answer.Status, code):
		return line, false, errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
	default:
		lasting, _ := goingKeptUndoWords(code, goingAnswerMessage(answer))
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: lasting})
		}
	}
	return line, true, s.keepCallReversal(ctx, id, login, signIn, l, line)
}

func (s *server) keepCallReversal(ctx context.Context, id, login string, signIn goingGrant, l goingplan.Landing, line goingplan.UndoLine) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	state, _, err := goingrun.LockOwned(ctx, tx, id, login)
	if err != nil {
		return err
	}
	if !goingrun.Ended(state) {
		return errorf(apicode.GoingRunNotEnded, "the run has not ended")
	}
	reason := keptGoingReason(line)
	if strings.HasPrefix(reason, goingKeptRefusedWords) {
		reason = goingKeptRefusedWords
	}
	if err := goingplan.KeepReversal(ctx, tx, id, l, line, reason); err != nil {
		return err
	}
	if err := s.confirmGoingSignInOn(ctx, tx, signIn); err != nil {
		return err
	}
	return tx.Commit(ctx)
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

func (s *server) goingKeptCall(arguments json.RawMessage) bool {
	call, err := goingapi.ParseCall(arguments)
	if err != nil {
		return false
	}
	operation, _, err := s.goingAPI.Resolve(call)
	return err == nil && operation.Kept != ""
}

func (a *AgentListener) goingRowSights(ctx context.Context, request agentwire.CallRequest) goingplan.Sights {
	sights := goingplan.Sights{}
	pool := a.s.deps.Store.Pool
	caller, refused := a.authorizeCallOn(ctx, pool, request, false)
	if refused != nil {
		return sights
	}
	plan, err := goingplan.PlanOf(ctx, pool, request.Run, model.CanonicalLogin(caller.actor.ID))
	if err != nil || plan == nil || plan.Number != request.Row.Plan || request.Row.Row < 0 || request.Row.Row >= len(plan.Rows) {
		return sights
	}
	landings, err := goingplan.Landings(ctx, pool, request.Run)
	if err != nil {
		return sights
	}
	backend, err := a.s.goingPlanBackend(ctx, pool, caller.actor)
	if err != nil {
		return sights
	}
	row := plan.Rows[request.Row.Row]
	rows := []goingplan.Row{row}
	if resolved, err := goingplan.ResolveCreates(row, goingCreatedRecords(plan.Number, landings)); err == nil {
		rows = append(rows, resolved)
	}
	sights.See(ctx, backend.lookups, rows...)
	return sights
}
