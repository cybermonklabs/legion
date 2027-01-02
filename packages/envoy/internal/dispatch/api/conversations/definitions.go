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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const definitionAnswerDescription = "The id of a definition whose side question the session was asked takes its answer the same way: " +
	"202 with the definition's id, state and stored answer, to a repeat too, and while it waits for one also to an error, which stores nothing. " +
	"Once the question's wait has ended with no answer, either is 409 DEFINITION_ANSWER_LATE. " +
	"To a caller that does not see what the definition is about, the id reads as one no comment has. " +
	"To another session than the one asked, it does at /api/v2, and /api/v1 answers 403 REPLY_FORBIDDEN."

var definitionLateRefusal = apicode.Refusal{Condition: apicode.DefinitionAnsweredLate, Code: apicode.DefinitionAnswerLate}

type definitionAnswerRead struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Body  string `json:"body"`
}

const notTheDefinitionsWriter = "only the session a definition's side question went to answers it"

// requireAskedSession refuses an answer to the definition whose side question went to writer from any
// other caller: at /api/v2 as one to an id that names nothing, at /api/v1 with 403 REPLY_FORBIDDEN.
func (s *Server) requireAskedSession(w http.ResponseWriter, r *http.Request, route core.ApiRoute, writer string, supplied *model.Actor) bool {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return false
	}
	actor, err := s.RecordedActor(r, caller, human, supplied)
	if err == nil {
		if actor.ID == writer {
			return true
		}
		err = core.Errorf(apicode.ReplyForbidden, notTheDefinitionsWriter)
	}
	var refused *apicode.Refused
	if core.RequestAPIVersion(r) == core.ApiV2 && errors.As(err, &refused) {
		id := r.PathValue("id")
		if err = missingCommentV2(id); route.ProjectOf == core.ProjectPathMessageForAPI {
			err = conversationkit.MissingMessageV2(id)
		}
	}
	s.WriteHandlerError(w, r, err)
	return false
}

func (s *Server) answerDefinitionFrame(w http.ResponseWriter, r *http.Request, actor model.Actor, body *string) bool {
	if s.Deps.Store == nil {
		return false
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		return false
	}
	ctx := r.Context()
	var (
		writer, question, answer string
		open                     bool
	)
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select coalesce(writer, ''), coalesce(agent_question, ''), coalesce(agent_answer, ''),
			created_at + $2::interval > now()
		from definitions where id = $1::uuid`, id, conversationkit.IntervalOf(core.SideQuestionWait)).Scan(&writer, &question, &answer, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	switch {
	case question == "" || writer != actor.ID:
		core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		return true
	case answer != "":
		core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: graphkit.DefinitionAgentAnswered, Body: answer})
		return true
	case !open:
		core.WriteError(w, r, apicode.DefinitionAnswerLate,
			"the side question's wait has ended: a definition takes the agent's answer for "+core.SideQuestionWait.String())
		return true
	case body == nil:
		core.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: graphkit.DefinitionAgentWaiting})
		return true
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	defer tx.Rollback(ctx)
	// The row stores the agent's session alone, so its trigger takes the agent's project from here where no use of that session
	// is recorded.
	if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_project', $1, true)`, core.Deref(actor.Project)); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	var kept string
	err = tx.QueryRow(ctx, `
		update definitions set agent_answer = $2, agent_answered_at = now(), question_owed = false, side_question_claimed_at = null
		where id = $1::uuid and agent_answer is null and writer = $3 and agent_question is not null
		returning agent_answer`, id, *body, actor.ID).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select coalesce(agent_answer, '') from definitions where id = $1::uuid`, id).Scan(&kept)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if kept == "" {
		core.WriteError(w, r, apicode.ReplyForbidden, notTheDefinitionsWriter)
		return true
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	routing.WriteJSON(w, http.StatusAccepted, definitionAnswerRead{ID: id, State: graphkit.DefinitionAgentAnswered, Body: kept})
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
