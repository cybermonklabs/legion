package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type editMessageInput struct {
	Body  string       `json:"body" required:"true"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) editMessage(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, false)
	if s.refusedDirectPostWrite(w, r) || !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input editMessageInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editMessageInput) {
	s.editCommentAs(w, r, actor, editCommentInput{Body: input.Body, Actor: input.Actor}, nil)
}

func (s *server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	r = core.AsMessageRoute(r, false)
	if s.refusedDirectPostWrite(w, r) || !core.RequireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}
