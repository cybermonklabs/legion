package going

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func goingCallEffect(effect *goingplan.Effect) bool {
	return effect != nil && (effect.Kind == "call" || effect.Kind == "made")
}

func goingCallFieldsSaying(effect *goingplan.Effect, words string) []goingplan.UndoField {
	fields := make([]goingplan.UndoField, 0, max(len(effect.Fields), 1))
	for _, field := range effect.Fields {
		fields = append(fields, goingplan.UndoField{Field: field, Message: words})
	}
	if len(fields) == 0 {
		fields = append(fields, goingplan.UndoField{Message: words})
	}
	return fields
}

func goingUnchecked(line goingplan.UndoLine) bool {
	return len(line.Fields) != 0 && !slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool {
		return field.OK || field.Message != GoingUncheckedWords
	})
}

const goingOwnVersionsStatement = `select coalesce((select max(v.number) from artifact_versions v where v.artifact_id = $1::text::uuid), 0),
	(select count(*) from artifact_versions v where v.artifact_id = $1::text::uuid and v.number > $3) = (select count(distinct e.payload->'version'->>'number')
		from artifacts a join events e on e.issue_key = a.issue_key or e.artifact_id = a.id
		where a.id = $1::text::uuid and e.type = 'artifact.version' and e.payload->>'artifact_id' = $1
		and (e.payload->'version'->>'number')::int > $3 and e.actor->'act'->>'run' = $2)
	and not exists (select from going_plan_landings l where l.run_id = $2::text::uuid and (l.plan, l.row) > ($4, $5)
		and l.effect->'undo'->>'path' like '/api/v2/artifacts/' || $1 || '/%'
		and (l.reversal is null or jsonb_path_exists(l.reversal, '$.fields[*] ? (@.ok != true && !(@.beside == true))')))`

func (s *Server) goingUndoBody(ctx context.Context, run string, l goingplan.Landing) (map[string]any, error) {
	undo := l.Effect.Undo
	artifact, edits := s.GoingAPI.EditedDocument(undo.Method, undo.Path)
	read, numbered := undo.Body["version"].(float64)
	if _, err := uuid.Parse(artifact); !edits || err != nil || !numbered {
		return undo.Body, nil
	}
	var stands int
	var own bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, goingOwnVersionsStatement, artifact, run, int(read), l.Plan, l.Row).Scan(&stands, &own); err != nil {
		return nil, err
	}
	if !own || stands <= int(read) {
		return undo.Body, nil
	}
	body := maps.Clone(undo.Body)
	body["version"] = stands
	return body, nil
}

func (s *Server) undoGoingCall(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, l goingplan.Landing, atCommit store.BeforeCommit) (goingplan.UndoLine, bool, error) {
	line := goingplan.UndoLine{Plan: l.Plan, Row: l.Row, Fields: []goingplan.UndoField{}}
	effect := l.Effect
	if l.Reversal != nil {
		return *l.Reversal, true, nil
	}
	if effect.Undo == nil {
		line.Fields = goingCallFieldsSaying(effect, goingNotUndoneWords[effect.Leaves])
		return s.keepCallReversal(ctx, id, person, signIn, l, line)
	}
	reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, person)
	if err != nil {
		return line, false, err
	}
	read, err := goingplan.ReadUndo(ctx, reader.Lookups, effect)
	var hidden goingplan.Refusal
	switch {
	case errors.As(err, &hidden) || errors.Is(err, goingplan.ErrUnread):
		line.Fields = goingCallFieldsSaying(effect, GoingUncheckedWords)
		return line, true, nil
	case err != nil:
		return line, false, err
	}
	key := fmt.Sprintf("going.%s.undo.%d.%d", id, l.Plan, l.Row)
	if !read.Stands {
		reversed, _, err := requestkit.Of(s.Server).RequestKeysHeld(ctx, s.Deps.Store.Pool, model.CanonicalLogin(person.ID), key)
		if err != nil {
			return line, false, err
		}
		if !reversed {
			line.Fields = append(line.Fields, keptGoingCallFields(effect, read.Record)...)
			return s.keepCallReversal(ctx, id, person, signIn, l, line)
		}
	}
	body, err := s.goingUndoBody(ctx, id, l)
	if err != nil {
		return line, false, err
	}
	undo, err := json.Marshal(body)
	if body == nil {
		undo = nil
	}
	if err != nil {
		return line, false, err
	}
	call := goingplan.Call{Method: effect.Undo.Method, Path: effect.Undo.Path, Body: undo}
	post := ""
	if operation, values, err := s.GoingAPI.Resolve(*effect.Undo); err == nil {
		post = values["id"]
		call.Keyed = operation.Keyed
		if operation.Since.Match {
			_, pattern, _ := strings.Cut(operation.Since.Read, " ")
			if checked, err := goingapi.Path(pattern, values); err != nil || checked != effect.Read {
				return line, false, fmt.Errorf("the Undo of row %d takes If-Match from %s, a read the row did not check", l.Row, operation.Since.Read)
			}
			call.IfMatch = read.Tag
		}
	}
	sent, err := goingMentionsSent(ctx, s.Deps.Store.Pool, id, post)
	if err != nil {
		return line, false, err
	}
	if err := s.ConfirmGoingSignInOn(ctx, s.Deps.Store.Pool, signIn); err != nil {
		return line, false, err
	}
	answer, code, passes, err := s.ServeGoingCallReversal(ctx, GoingBarCaller(person, true, id), call, key, atCommit)
	if err != nil {
		return line, false, err
	}
	switch {
	case answer.Status >= 200 && answer.Status < 300, code == apicode.KeyCommitted:
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, undoneGoingField(field))
		}
	case code == apicode.WriteConflict:
		return line, false, &reversalConflict{refusal: core.WriteConflictRefusal(reversalMetAnother)}
	case code == apicode.KeyInFlight:
		return line, false, core.ErrRequestKeyTakenOver
	case httpoutage.Is(answer.Status) || answer.Status >= 500 || answer.Cut:
		return line, false, fmt.Errorf("the write route did not reverse row %d (HTTP %d %s)", l.Row, answer.Status, goingCodeWords(code))
	case call.IfMatch != "" && code == apicode.PreconditionFailed:
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, keptGoingField(field, nil))
		}
	case answer.Status == http.StatusUnauthorized:
		if err := s.ConfirmGoingSignInOn(ctx, s.Deps.Store.Pool, signIn); err != nil {
			return line, false, err
		}
		return line, false, core.Errorf(apicode.NoIdentity, "%s", GoingAnswerMessage(code, answer))
	case goingUndoRefusalPasses(answer.Status, code):
		return line, false, core.Errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
	case passes:
		return s.refusedGoingCall(ctx, id, person, signIn, reader, l, line, code, answer)
	default:
		lasting := GoingKeptRefusedWords + ": " + GoingAnswerMessage(code, answer)
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: lasting})
		}
	}
	for i := range line.Fields {
		if sent && line.Fields[i].OK {
			line.Fields[i].Message = goingMentionsStaySentWords
		}
	}
	left, err := s.goingCallLeft(ctx, id, effect, line)
	if err != nil {
		return line, false, err
	}
	line.Fields = append(line.Fields, left...)
	return s.keepCallReversal(ctx, id, person, signIn, l, line)
}

func (s *Server) refusedGoingCall(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, reader *PlanBackend, l goingplan.Landing, line goingplan.UndoLine, code apicode.Code, answer agentwire.CallAnswer) (goingplan.UndoLine, bool, error) {
	read, err := goingplan.ReadUndo(ctx, reader.Lookups, l.Effect)
	var hidden goingplan.Refusal
	switch {
	case errors.As(err, &hidden) || errors.Is(err, goingplan.ErrUnread):
		line.Fields = append(line.Fields, goingCallFieldsSaying(l.Effect, GoingUncheckedWords)...)
		return line, true, nil
	case err != nil:
		return line, false, err
	case !read.Stands:
		line.Fields = append(line.Fields, keptGoingCallFields(l.Effect, read.Record)...)
		return s.keepCallReversal(ctx, id, person, signIn, l, line)
	}
	refused := GoingKeptRefusedWords + ": " + GoingAnswerMessage(code, answer)
	for _, field := range l.Effect.Fields {
		line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: refused})
	}
	return line, true, nil
}

func keptGoingCallFields(effect *goingplan.Effect, record map[string]json.RawMessage) []goingplan.UndoField {
	kept := keptGoingField("", nil)
	var suggestion struct {
		Accepted *bool `json:"accepted"`
	}
	if slices.Contains(effect.Compare, "suggestion") && json.Unmarshal(record["suggestion"], &suggestion) == nil && suggestion.Accepted != nil {
		kept.Message = goingSuggestionRejectedWords
		if *suggestion.Accepted {
			kept.Message = goingSuggestionAcceptedWords
		}
		var writer goingplan.UndoWriter
		if json.Unmarshal(record["resolved_by"], &writer) == nil && writer.ID != "" {
			kept.By = &writer
		}
	}
	fields := make([]goingplan.UndoField, 0, len(effect.Fields))
	for _, field := range effect.Fields {
		kept.Field = field
		fields = append(fields, kept)
	}
	return fields
}

func (s *Server) keepCallReversal(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, l goingplan.Landing, line goingplan.UndoLine) (goingplan.UndoLine, bool, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return line, true, err
	}
	defer tx.Rollback(ctx)
	state, err := goingrun.LockOwned(ctx, tx, id, person)
	if err != nil {
		return line, true, err
	}
	if !goingrun.Ended(state) {
		return line, true, core.Errorf(apicode.GoingRunNotEnded, "the run has not ended")
	}
	var kept *goingplan.UndoLine
	if err := tx.QueryRow(ctx, `select reversal from going_plan_landings where run_id = $1::uuid and plan = $2 and row = $3`,
		id, l.Plan, l.Row).Scan(&kept); err != nil {
		return line, true, err
	}
	if kept != nil {
		return *kept, true, nil
	}
	reason := keptGoingReason(line)
	if strings.HasPrefix(reason, GoingKeptRefusedWords) {
		reason = GoingKeptRefusedWords
	}
	if err := goingplan.KeepReversal(ctx, tx, id, l, line, reason); err != nil {
		return line, true, err
	}
	if err := s.ConfirmGoingSignInOn(ctx, tx, signIn); err != nil {
		return line, true, err
	}
	return line, true, tx.Commit(ctx)
}

const (
	goingMentionsStaySentWords   = "reversed; the mentions it sent stay sent"
	goingSuggestionAcceptedWords = "kept; the suggestion was accepted since"
	goingSuggestionRejectedWords = "kept; the suggestion was rejected since"
)

func goingMentionsSent(ctx context.Context, q core.Queryer, run, post string) (bool, error) {
	if uuid.Validate(post) != nil {
		return false, nil
	}
	var sent bool
	err := q.QueryRow(ctx, `select exists (select from delivery_intents d join events e on e.id = d.event_id
		where d.post_kind in ('comment', 'message') and d.post_id = $1::uuid and d.reason = $2
		and e.actor->'act'->>'run' = $3)`, post, model.IntentReasonMention, run).Scan(&sent)
	return sent, err
}

const goingRowUnknownWords = "Dispatch lost the answer while it wrote this change, so the change may have been made. Check before you ask for it again."

const goingRowBegunWords = "Dispatch began this change and did not finish it, so the change may have been made. Check before you ask for it again."

const goingRowUnknownUndoWords = "This change may have been made. Undo cannot tell, so it was not undone. Check it."

func (s *Server) goingGrantAtCommit(run, token string) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := goingrun.LockLease(ctx, tx, run, token); errors.Is(err, pgx.ErrNoRows) {
			return core.Errorf(apicode.GoingPlanChanged, "the run ended before this change was stored")
		} else if err != nil {
			return err
		}
		ctx = store.WithOwnerRules(ctx, "check a command-bar run's grant at the commit of its write", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
		grant, err := ReadGoingGrant(ctx, tx, run, true)
		if err == nil {
			switch grant.Kind {
			case core.GoingGrantSignIn:
				err = s.GoingSignInStands(ctx, tx, grant, false, membershipNotEnded)
			case core.GoingGrantIAP:
				err = s.goingMembershipStands(ctx, tx, grant.Login, membershipNotEnded)
			case core.GoingGrantToken:
				_, err = s.goingTokenCaller(ctx, tx, grant, run, goingShareLock(true))
			}
		}
		if goingApprovalDenied(err) {
			return core.Errorf(apicode.GoingPlanChanged, "your sign-in ended")
		}
		return err
	}
}

func (s *Server) goingApprovalAtCommit(run, token string, plan int, login string) store.BeforeCommit {
	grantStands := s.goingGrantAtCommit(run, token)
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := grantStands(ctx, tx); err != nil {
			return err
		}
		return s.goingApprovalStands(ctx, tx, run, plan, login, false, membershipNotEnded)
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
func (s *Server) ServeGoingCall(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, key string, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, time.Duration) {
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
func (s *Server) ServeGoingCallReversal(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, key string, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, bool, error) {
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

func (s *Server) sendGoingWrite(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, header http.Header, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, time.Duration) {
	answer, code, got := s.serveGoingWrite(ctx, caller, call, header, atCommit)
	return answer, code, goingQueueWait(answer, code, got)
}

func (s *Server) serveGoingWrite(ctx context.Context, caller core.ResolvedCaller, call goingplan.Call, header http.Header, atCommit store.BeforeCommit) (agentwire.CallAnswer, apicode.Code, http.Header) {
	ctx = withGoingCaller(core.WithGoingWriteCheck(context.WithValue(ctx, core.RequestViewerKey{}, nil), atCommit), caller)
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
	answer := agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut, ContentType: out.header.Get("Content-Type")}
	if out.code == apicode.OAuthScopeRequired || out.status == http.StatusForbidden && out.header.Get("WWW-Authenticate") != "" {
		answer.Challenge = new(out.header.Get("WWW-Authenticate"))
	}
	return answer, out.code, out.header
}

func (a *AgentListener) carryOutCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller core.ResolvedCaller,
	try goingTry,
	plan int,
	row goingplan.Row,
	call goingplan.Call,
	lookups goingplan.Lookups,
	busy *time.Duration,
	guard *goingWordsGuard,
	moved func() *apirefusal.AgentRefusal,
) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	var none agentwire.CallAnswer
	landing := goingplan.Landing{Plan: plan, Row: row.Number, Step: request.Step, Call: request.Call}
	if !call.Keyed {
		if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.MarkSent); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	serving, began := ctx, new(atomic.Bool)
	if guard != nil {
		serving = store.WithBeforeCommit(ctx, guard.check)
	}
	if row.Document != nil {
		serving = docs.WithReviewedDocument(serving, row.Document.Token)
	}
	if call.Outside {
		serving = core.WithGoingOutsideAct(serving, func(ctx context.Context, tx pgx.Tx) error {
			if began.Load() || !call.Keyed {
				return nil
			}
			return goingplan.MarkSent(ctx, tx, request.Run, plan, row.Number)
		}, began)
	}
	answer, code, wait := Of(a.S).ServeGoingCall(serving, caller, call, goingplan.CallKey(request.Run, plan, row), Of(a.S).goingApprovalAtCommit(request.Run, request.LeaseToken, plan, caller.Actor.ID))
	if began.Load() && (answer.Status < 200 || answer.Status >= 300) && code != apicode.KeyCommitted {
		return a.finishUnknownCall(ctx, request, landing, goingRowBegunWords)
	}
	if guard != nil && guard.lost.Load() {
		if guard.passedInAWrite() {
			return a.finishUnknownCall(ctx, request, landing, goingRowUnknownWords)
		}
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		landing.Answer = agentwire.CallAnswer{Status: http.StatusFailedDependency, Body: apirefusal.AgentBody(apicode.AgentRowSkipped, goingRowWordsLost)}
		if _, err := a.finishGoingCall(ctx, request, landing, "skipped", false); err != nil {
			return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		return none, GoingAgentRefusal(apicode.AgentRowSkipped, "%s", goingRowWordsLost)
	}
	if wait > 0 && !a.Plans {
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		*busy = wait
		return none, nil
	}
	named := !code.IsZero() && code != apicode.InternalError
	retry := func(agentCode apicode.Code, message string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		return none, apirefusal.AgentError(agentCode, message, code.Name())
	}
	switch {
	case code == apicode.KeyCommitted || code == apicode.AnswerNotKept && answer.Status >= 200 && answer.Status < 300:
		body, _ := json.Marshal(map[string]string{"message": goingAnswerLostWords})
		landing.Answer = agentwire.CallAnswer{Status: http.StatusOK, ContentType: "application/json", Body: body}
		return a.keepCallLanding(ctx, request, landing, "done")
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
		effect.Document = goingplan.DocumentAgain(ctx, lookups, row.Document)
		landing.Answer, landing.Effect = goingCallAnswer(answer.Status, effect), effect
		return a.keepCallLanding(ctx, request, landing, "done")
	case code == apicode.KeyInFlight && try.final:
		return a.finishUnknownCall(ctx, request, landing, goingRowUnknownWords)
	case code == apicode.SigninUnavailable:
		return retry(apicode.AgentSignInUnavailable, goingRouteWords(answer))
	case answer.Challenge != nil:
		if !call.Keyed {
			if err := a.markGoingCall(ctx, request, plan, row.Number, goingplan.ReturnSent); err != nil {
				return none, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
			}
		}
		return none, goingScopeEnded(answer)
	case !try.final && (code == apicode.KeyInFlight || named && (answer.Status >= 500 || goingPassingCodes[code])):
		return retry(apicode.AgentCallFailed, goingRouteWords(answer))
	case !named && answer.Status >= 500 && !call.Keyed:
		return a.finishUnknownCall(ctx, request, landing, goingRowUnknownWords)
	case !named && answer.Status >= 500 && !try.final:
		return retry(apicode.AgentCallFailed, "the canonical route did not record the row's outcome")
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
	_, editsBlocks := Of(a.S).GoingAPI.EditedDocument(call.Method, call.Path)
	switch {
	case call.IfMatch != "" && code == apicode.PreconditionFailed:
		told = goingRowMovedWords
	case editsBlocks && code == apicode.PreconditionFailed:
		told = goingDocumentMovedWords
	}
	if !named && answer.Status >= 500 {
		code, told = try.refusal()
	}
	if code.IsZero() {
		code = apicode.AgentCallFailed
	}
	landing.Answer = agentwire.CallAnswer{Status: answer.Status, Body: apirefusal.AgentBody(code, told), ContentType: "application/json"}
	state := "failed"
	if call.Keyed && code != apicode.AnswerNotKept && (answer.Status < http.StatusBadRequest || answer.Status >= http.StatusInternalServerError) {
		landing.Answer, state = a.unmadeCallOutcome(ctx, a.S.Deps.Store.Pool, request, landing.Answer)
	}
	return a.keepCallLanding(ctx, request, landing, state)
}

type goingWordsGuard struct {
	check   store.BeforeCommit
	lost    atomic.Bool
	passing sync.Mutex
	passed  []*store.Attempt
}

func (a *AgentListener) goingWordsGuard(reader model.Actor, run string) *goingWordsGuard {
	guard := &goingWordsGuard{}
	guard.check = func(ctx context.Context, tx pgx.Tx) error {
		backend, err := Of(a.S).GoingPlanReader(ctx, tx, reader)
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
		return core.Errorf(apicode.GoingPlanChanged, "%s", goingRowWordsLost)
	}
	g.passing.Lock()
	defer g.passing.Unlock()
	g.passed = append(g.passed, store.AttemptFrom(ctx))
	return nil
}

func (g *goingWordsGuard) passedInAWrite() bool {
	g.passing.Lock()
	defer g.passing.Unlock()
	return slices.ContainsFunc(g.passed, func(attempt *store.Attempt) bool { return attempt == nil || len(attempt.Durable()) != 0 })
}

func (a *AgentListener) finishUnknownCall(ctx context.Context, request agentwire.CallRequest, landing goingplan.Landing, words string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	landing.Answer = agentwire.CallAnswer{Status: http.StatusAccepted, ContentType: "application/json",
		Body: apirefusal.AgentBody(apicode.AgentCallUnknown, words)}
	return a.keepCallLanding(ctx, request, landing, "unknown")
}

func (a *AgentListener) unmadeCallOutcome(ctx context.Context, q core.Queryer, request agentwire.CallRequest, failed agentwire.CallAnswer) (agentwire.CallAnswer, string) {
	unknown := agentwire.CallAnswer{Status: http.StatusAccepted, ContentType: "application/json", Body: apirefusal.AgentBody(apicode.AgentCallUnknown, goingRowUnknownWords)}
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return unknown, "unknown"
	}
	login := model.CanonicalLogin(lease.Login)
	plan, err := goingplan.PlanOf(ctx, q, request.Run, login)
	if err != nil || plan == nil || plan.Number != request.Row.Plan || request.Row.Row < 0 || request.Row.Row >= len(plan.Rows) {
		return unknown, "unknown"
	}
	row := plan.Rows[request.Row.Row]
	if !goingplan.IsCall(row.Tool) || row.Kept() {
		return failed, "failed"
	}
	landings, err := goingplan.Landings(ctx, q, request.Run)
	if err != nil {
		return unknown, "unknown"
	}
	committed, running, err := a.goingCallKeyHeld(ctx, q, login, request.Run, plan.Number, row, landings)
	switch {
	case err == nil && committed:
		body, _ := json.Marshal(map[string]string{"message": goingAnswerLostWords})
		return agentwire.CallAnswer{Status: http.StatusOK, ContentType: "application/json", Body: body}, "done"
	case err != nil || running:
		return unknown, "unknown"
	}
	return failed, "failed"
}

func (a *AgentListener) goingCallKeyHeld(ctx context.Context, q core.Queryer, login, run string, plan int, row goingplan.Row, landings []goingplan.Landing) (committed, running bool, err error) {
	sent, err := goingplan.ResolveCreates(row, goingCreatedRecords(plan, landings))
	if err != nil {
		return false, false, nil
	}
	if _, operation, err := Of(a.S).goingRowCall(sent); err != nil || !operation.Keyed {
		return false, false, nil
	}
	return requestkit.Of(a.S).RequestKeysHeld(ctx, q, login, goingplan.CallKey(run, plan, sent))
}

func (a *AgentListener) keepCallLanding(ctx context.Context, request agentwire.CallRequest, landing goingplan.Landing, state string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	kept, err := a.finishGoingCall(ctx, request, landing, state, false)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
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

const goingAnswerLostWords = "Dispatch made this change but lost its answer, so it cannot name what the change made or undo it."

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
	backend, err := Of(a.S).GoingPlanBackend(ctx, pool, caller.Actor)
	if err != nil {
		return sights
	}
	backend.Lookups.Lists = &goingplan.ListReads{}
	row := plan.Rows[request.Row.Row]
	rows := []goingplan.Row{row}
	if resolved, err := goingplan.ResolveCreates(row, goingCreatedRecords(plan.Number, landings)); err == nil {
		rows = append(rows, resolved)
	}
	sights.See(ctx, backend.Lookups, rows...)
	return sights
}
