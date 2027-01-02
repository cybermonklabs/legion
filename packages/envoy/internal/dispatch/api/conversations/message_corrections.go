package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type EditMessageInput struct {
	Body  string       `json:"body" required:"true"`
	Actor *model.Actor `json:"actor"`
}

func (s *Server) editMessage(w http.ResponseWriter, r *http.Request) {
	r = conversationkit.AsMessageRoute(r, false)
	if s.RefusedDirectPostWrite(w, r) || !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input EditMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *Server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input EditMessageInput) {
	s.editCommentAs(w, r, actor, EditCommentInput{Body: input.Body, Actor: input.Actor}, nil)
}

func (s *Server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	r = conversationkit.AsMessageRoute(r, false)
	if s.RefusedDirectPostWrite(w, r) || !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor, nil)
}
