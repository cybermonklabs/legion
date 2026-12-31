package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var definitionLateRefusal = apicode.Refusal{Condition: apicode.DefinitionAnsweredLate, Code: apicode.DefinitionAnswerLate}

type definitionAnswerRead struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Body  string `json:"body"`
}

type DefinitionQuestion struct {
	writer, question, answer string
	open                     bool
}

func (asked *DefinitionQuestion) Asks(session string) bool {
	return asked.question != "" && asked.writer == session
}

func (asked *DefinitionQuestion) LateRefusal() error {
	if asked.answer != "" || asked.open {
		return nil
	}
	return core.Errorf(apicode.DefinitionAnswerLate,
		"the side question's wait has ended: a definition takes the agent's answer for %s", core.SideQuestionWait)
}

func (s *Server) DefinitionQuestionOf(ctx context.Context, q core.Queryer, id string) (*DefinitionQuestion, error) {
	if s.Deps.Store == nil {
		return nil, nil
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil
	}
	var asked DefinitionQuestion
	err := q.QueryRow(ctx, `
		select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
			created_at + $2::interval > now()
		from definitions where id = $1::uuid`, id, core.IntervalOf(core.SideQuestionWait)).Scan(&asked.writer, &asked.question, &asked.answer, &asked.open)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &asked, nil
}

func (s *Server) questionToCaller(r *http.Request, id string, supplied *model.Actor) (*DefinitionQuestion, error) {
	asked, err := s.DefinitionQuestionOf(r.Context(), s.Database(), id)
	if err != nil || asked == nil {
		return nil, err
	}
	caller, human, ok := core.AdmittedCallerOf(r)
	if !ok || human {
		return nil, nil
	}
	actor, _, err := s.ResolveBearerSession(r, caller, supplied)
	var refused *apicode.Refused
	if errors.As(err, &refused) {
		return nil, nil
	}
	if err != nil || !asked.Asks(actor.ID) {
		return nil, err
	}
	return asked, nil
}

const notTheDefinitionsWriter = "only the session a definition's side question went to answers it"

func (s *Server) answerDefinitionFrame(w http.ResponseWriter, r *http.Request, actor model.Actor, input MessageReplyInput, asked *DefinitionQuestion) {
	id, ctx := r.PathValue("id"), r.Context()
	if !asked.Asks(actor.ID) {
		core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		return
	}
	if err := asked.LateRefusal(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if asked.answer != "" {
		core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentAnswered, Body: asked.answer})
		return
	}
	if input.Body == nil {
		core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentWaiting})
		return
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var kept string
	err = tx.QueryRow(ctx, `
		update definitions set agent_answer = $2, agent_answered_at = now(), question_owed = false, side_question_claimed_at = null
		where id = $1::uuid and agent_answer is null and writer = $3 and agent_question is not null
		returning agent_answer`, id, *input.Body, actor.ID).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select coalesce(agent_answer, '') from definitions where id = $1::uuid`, id).Scan(&kept)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if kept == "" {
		core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentAnswered, Body: kept})
}

func (s *Server) repeatsAsTheDefinitionsWriter(w http.ResponseWriter, r *http.Request, id string) bool {
	var input MessageReplyInput
	var err error
	if r.Body != http.NoBody {
		err = core.DecodeJSON(r, &input)
	} else if caller, _, _ := core.AdmittedCallerOf(r); !core.CredentialProvesSession(caller) {
		unread := core.Errorf(apicode.KeyInFlight,
			"the first request under this key ended while this one's body, which names its session, arrived and was not kept: ask again under the same key")
		unread.RetryAfter = 1
		err = unread
	}
	var asked *DefinitionQuestion
	if err == nil {
		asked, err = s.questionToCaller(r, id, input.Actor)
	}
	if asked != nil {
		return true
	}
	w.Header().Del(contracts.IdempotencyReplayedHeader)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case core.RequestAPIVersion(r) == core.ApiV2:
		s.requireAnsweredMessageV2(w, r, id, input.Actor)
	default:
		if _, named := s.RequireActor(w, r, input.Actor); named {
			core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		}
	}
	return false
}

func (s *Server) replayDefinitionAnswer(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) bool {
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	var defined bool
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select exists (select from definitions where id = $1::uuid)`, id).Scan(&defined); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if !defined {
		return false
	}
	if !s.repeatsAsTheDefinitionsWriter(w, r, id) {
		return true
	}
	var kept definitionAnswerRead
	if err := json.Unmarshal(stored, &kept); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the kept answer to definition %s's side question: %w", id, err))
		return true
	}
	s.WriteRefreshed(w, r, status, stored, kept)
	return true
}
