package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
)

type harnessSideQuestionInput struct {
	Question   string `json:"question" required:"true"`
	Schema     string `json:"schema" required:"true"`
	DeadlineMS int    `json:"deadline_ms" required:"true"`
}

type harnessSideQuestionAnswer struct {
	Answer string    `json:"answer"`
	Fork   uuid.UUID `json:"fork"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/side-question", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate, Scope: scopeSession, SessionPath: "session_id", OAuthScopes: v2PersonScope,
		Description: "Ask a read-only fork of this harness session using its own broker token. " +
			"Use schema text or yes_no and give deadline_ms from 1 to 30000. The source conversation is unchanged.",
		Resource: "side-question", Kind: kindComputation, Handler: s.createHarnessSideQuestion, NoCommand: "program-only: invoked by the session's hook",
		Body:  requestBody{Kind: bodyJSON, Type: harnessSideQuestionInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: harnessSideQuestionAnswer{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.SideQuestionWrongCaller, Code: apicode.ReplyForbidden},
			{Condition: apicode.SideQuestionBadTarget, Code: apicode.SessionIDInput},
			{Condition: apicode.SideQuestionBadInput, Code: apicode.MessageInput},
			{Condition: apicode.SideQuestionMissedDeadline, Code: apicode.SideQuestionTimeout},
			{Condition: apicode.SideQuestionBadAnswer, Code: apicode.SideQuestionUnparsed},
			{Condition: apicode.SideQuestionDidNotComplete, Code: apicode.StreamUnavailable},
		},
	}
})

func (s *server) createHarnessSideQuestion(w http.ResponseWriter, r *http.Request) {
	target, err := uuid.Parse(r.PathValue("session_id"))
	if err != nil || target == uuid.Nil || target.String() != r.PathValue("session_id") {
		writeError(w, r, apicode.SessionIDInput, "session_id must be a session UUID")
		return
	}
	kind, _ := s.credentialOf(r)
	actor, _, err := s.optionalActor(r)
	if err != nil || kind != credentialBrokerToken || actor.Kind != "session" || !actor.Proven ||
		actor.Credential == nil || actor.Credential.Session != target.String() || actor.ID != target.String() {
		writeError(w, r, apicode.ReplyForbidden, "only this session's broker token can ask its side question")
		return
	}
	in := v2Body[harnessSideQuestionInput](r)
	if strings.TrimSpace(in.Question) == "" || (in.Schema != "text" && in.Schema != "yes_no") || in.DeadlineMS <= 0 {
		writeError(w, r, apicode.MessageInput, "give a question, schema text or yes_no, and a positive deadline_ms")
		return
	}
	bound := time.Duration(min(in.DeadlineMS, 30_000)) * time.Millisecond
	ctx, cancel := context.WithTimeout(r.Context(), bound+500*time.Millisecond)
	defer cancel()
	answer, fork, err := s.askFork(ctx, target, legionsession.BTWQuestion{
		Question: in.Question, ActingFor: "session:" + target.String(), Deadline: bound,
	}, in.Schema)
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, harnessSideQuestionAnswer{Answer: answer, Fork: fork})
	case errors.Is(err, legionsession.ErrForbidden):
		writeError(w, r, apicode.ReplyForbidden, "the harness refused that session's side question")
	case errors.Is(err, legionsession.ErrSideQuestionTimeout), errors.Is(err, context.DeadlineExceeded):
		writeError(w, r, apicode.SideQuestionTimeout, err.Error())
	case errors.Is(err, ErrSideQuestionUnparsed):
		writeError(w, r, apicode.SideQuestionUnparsed, err.Error())
	default:
		writeError(w, r, apicode.StreamUnavailable, "the harness could not answer the side question")
	}
}
