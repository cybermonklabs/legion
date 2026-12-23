package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type editMessageInput struct {
	Body  string       `json:"body" required:"true"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) editMessage(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, false)
	if s.refusedDirectPostWrite(w, r) || !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input editMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editMessageAs(w, r, actor, input)
}

func (s *server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editMessageInput) {
	s.editCommentAs(w, r, actor, editCommentInput{Body: input.Body, Actor: input.Actor}, nil)
}

func (s *server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	r = asMessageRoute(r, false)
	if s.refusedDirectPostWrite(w, r) || !requireUUIDPath(w, r, "message", apicode.MessageIDInput) {
		return
	}
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.deleteCommentAs(w, r, actor)
}
