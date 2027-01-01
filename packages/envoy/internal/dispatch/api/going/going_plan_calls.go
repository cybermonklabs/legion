package going

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		return field.OK || field.Message != core.GoingUncheckedWords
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
	artifact, onArtifact := strings.CutPrefix(undo.Path, "/api/v2/artifacts/")
	artifact, edits := strings.CutSuffix(artifact, "/block-edits")
	read, numbered := undo.Body["version"].(float64)
	if _, err := uuid.Parse(artifact); undo.Method != http.MethodPost || !onArtifact || !edits || err != nil || !numbered {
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
		line.Fields = goingCallFieldsSaying(effect, goingSentNotUndoneWords)
		return line, true, s.keepCallReversal(ctx, id, person, signIn, l, line)
	}
	reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, person)
	if err != nil {
		return line, false, err
	}
	read, err := goingplan.ReadUndo(ctx, reader.Lookups, effect)
	var hidden goingplan.Refusal
	switch {
	case errors.As(err, &hidden) || errors.Is(err, goingplan.ErrUnread):
		line.Fields = goingCallFieldsSaying(effect, core.GoingUncheckedWords)
		return line, true, nil
	case err != nil:
		return line, false, err
	}
	if !read.Stands {
		line.Fields = append(line.Fields, keptGoingCallFields(effect, read.Record)...)
		return line, true, s.keepCallReversal(ctx, id, person, signIn, l, line)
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
	answer, code, passes, err := s.ServeGoingCallReversal(ctx, core.GoingBarCaller(person, true, id), call, fmt.Sprintf("going.%s.undo.%d.%d", id, l.Plan, l.Row), atCommit)
	if err != nil {
		return line, false, err
	}
	switch {
	case answer.Status >= 200 && answer.Status < 300, code == apicode.KeyCommitted, code == apicode.AnswerNotKept:
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, undoneGoingField(field))
		}
	case httpoutage.Is(answer.Status) || answer.Status >= 500 || answer.Cut || code == apicode.KeyInFlight:
		return line, false, fmt.Errorf("the write route did not reverse row %d (HTTP %d %s)", l.Row, answer.Status, goingCodeWords(code))
	case call.IfMatch != "" && code == apicode.PreconditionFailed:
		for _, field := range effect.Fields {
			line.Fields = append(line.Fields, keptGoingField(field, nil))
		}
	case answer.Status == http.StatusUnauthorized:
		if err := s.ConfirmGoingSignInOn(ctx, s.Deps.Store.Pool, signIn); err != nil {
			return line, false, err
		}
		return line, false, core.Errorf(apicode.NoIdentity, "%s", core.GoingAnswerMessage(code, answer))
	case goingUndoRefusalPasses(answer.Status, code):
		return line, false, core.Errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
	case passes:
		return s.refusedGoingCall(ctx, id, person, signIn, reader, l, line, code, answer)
	default:
		lasting := core.GoingKeptRefusedWords + ": " + core.GoingAnswerMessage(code, answer)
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
	return line, true, s.keepCallReversal(ctx, id, person, signIn, l, line)
}

func (s *Server) refusedGoingCall(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, reader *core.PlanBackend, l goingplan.Landing, line goingplan.UndoLine, code apicode.Code, answer agentwire.CallAnswer) (goingplan.UndoLine, bool, error) {
	read, err := goingplan.ReadUndo(ctx, reader.Lookups, l.Effect)
	var hidden goingplan.Refusal
	switch {
	case errors.As(err, &hidden) || errors.Is(err, goingplan.ErrUnread):
		line.Fields = append(line.Fields, goingCallFieldsSaying(l.Effect, core.GoingUncheckedWords)...)
		return line, true, nil
	case err != nil:
		return line, false, err
	case !read.Stands:
		line.Fields = append(line.Fields, keptGoingCallFields(l.Effect, read.Record)...)
		return line, true, s.keepCallReversal(ctx, id, person, signIn, l, line)
	}
	refused := core.GoingKeptRefusedWords + ": " + core.GoingAnswerMessage(code, answer)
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

func (s *Server) keepCallReversal(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, l goingplan.Landing, line goingplan.UndoLine) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockEndedGoingRun(ctx, tx, id, person); err != nil {
		return err
	}
	reason := keptGoingReason(line)
	if strings.HasPrefix(reason, core.GoingKeptRefusedWords) {
		reason = core.GoingKeptRefusedWords
	}
	if err := s.keepGoingReversal(ctx, tx, id, signIn, l, line, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockEndedGoingRun(ctx context.Context, tx pgx.Tx, id string, person model.Actor) error {
	state, err := goingrun.LockOwned(ctx, tx, id, person)
	if err != nil {
		return err
	}
	if !goingrun.Ended(state) {
		return core.Errorf(apicode.GoingRunNotEnded, "the run has not ended")
	}
	return nil
}

func (s *Server) keepGoingReversal(ctx context.Context, tx pgx.Tx, id string, signIn core.GoingGrant, l goingplan.Landing, line goingplan.UndoLine, reason string) error {
	if err := goingplan.KeepReversal(ctx, tx, id, l, line, reason); err != nil {
		return err
	}
	return s.ConfirmGoingSignInOn(ctx, tx, signIn)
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
