// message_corrections.go is PATCH and DELETE /api/v1/messages/{id} and PATCH and DELETE
// /api/v2/messages/{id}: the author of an issue message replaces its body, or withdraws it, as
// the edit and the delete of its comment (editCommentAs, deleteCommentAs) do, each answered as the
// bare message. A post of a direct conversation is refused 409 NOT_AN_ISSUE_MESSAGE with no text
// of it, whoever asks (refusedDirectPostWrite), as a comment route refuses it.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// editMessageInput is the body of PATCH /api/v1/messages/{id} and of PATCH /api/v2/messages/{id}.
//
// actor is who makes the edit, for a bearer caller that names its own session: the route is the
// author's, and an agent's message has an author of kind session, exactly as editCommentInput
// says of a comment. It carries no blocks and no base_revision, which the comment edit takes
// from the dashboard editor: no editor holds a message, so the block ids of an edited message
// follow its text.
type editMessageInput struct {
	Body  string       `json:"body" required:"true"`
	Actor *model.Actor `json:"actor"`
}

// editMessage answers PATCH /api/v1/messages/{id}: the edit editMessageAs makes, by the caller
// correctionActor resolves from the body's actor.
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

// editMessageAs rewrites the body of the post the path's {id} names as input asks, by actor, as
// the comment edit does (editCommentAs): the work of PATCH /api/v1/messages/{id} and PATCH
// /api/v2/messages/{id}, on a request marked as the message route's.
func (s *server) editMessageAs(w http.ResponseWriter, r *http.Request, actor model.Actor, input editMessageInput) {
	s.editCommentAs(w, r, actor, editCommentInput{Body: input.Body, Actor: input.Actor}, nil)
}

// deleteMessage answers DELETE /api/v1/messages/{id}: the delete of the post's comment
// (deleteCommentAs), by the caller correctionActor resolves from the body's actor.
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
