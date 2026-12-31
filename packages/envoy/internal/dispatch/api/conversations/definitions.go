package conversations

import (
	"encoding/json"
	"errors"
	"fmt"

	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type definitionAnswerRead struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Body  string `json:"body"`
}

func (s *Server) answerDefinitionFrame(w http.ResponseWriter, r *http.Request, actor model.Actor, input MessageReplyInput) bool {
	if s.Deps.Store == nil {
		return false
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	const notTheWriter = "only the session a definition's side question went to answers it"
	ctx := r.Context()
	var (
		writer, question, answer string
		open                     bool
	)
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
			created_at + $2::interval > now()
		from definitions where id = $1::uuid`, id, core.IntervalOf(core.SideQuestionWait)).Scan(&writer, &question, &answer, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	switch {
	case question == "" || writer != actor.ID:
		core.WriteError(w, r, apicode.ReplyForbidden, notTheWriter)
		return true
	case answer != "":
		routing.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentAnswered, Body: answer})
		return true
	case !open:
		core.WriteError(w, r, apicode.DefinitionAnswerLate,
			"the side question's wait has ended: a definition takes the agent's answer for "+core.SideQuestionWait.String())
		return true
	case input.Body == nil:
		routing.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentWaiting})
		return true
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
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
		return true
	}
	if kept == "" {
		core.WriteError(w, r, apicode.ReplyForbidden, notTheWriter)
		return true
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	routing.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: core.DefinitionAgentAnswered, Body: kept})
	return true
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
	var kept definitionAnswerRead
	if err := json.Unmarshal(stored, &kept); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the kept answer to definition %s's side question: %w", id, err))
		return true
	}
	routing.WriteJSON(w, status, kept)
	return true
}
