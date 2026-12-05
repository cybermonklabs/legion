package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// documentOwnerForHandler is the owner documentOwnerFromRequest answers for the path's project
// document, a deleted one answered as deleted says, writing its refusal itself where it answers
// none.
func (s *server) documentOwnerForHandler(w http.ResponseWriter, r *http.Request, deleted deletedDocument) (owner, bool) {
	_, documentOwner, err := s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r, deleted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return owner{}, false
	}
	return documentOwner, true
}

func (s *server) listArtifactAsks(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, readsDeleted)
	if !ok {
		return
	}
	state, err := parseAskListState(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, _, err := s.queryOwnerAsks(r.Context(), s.deps.Store.Pool, who, owner, state)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// At a cut each ask leaves out what the records at the cut do not give of it.
	trees := wantsDisplayTrees(r)
	if _, err := s.askFieldsAtTheCut(r.Context(), asks, elementsOf(""), trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	reads := shapedAsks(asks, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, reads)
}

// createArtifactAsk answers POST /api/v1/artifacts/{id}/asks: an ask on the project document or
// file the path's {id} names (createAskFor). A new ask is keyed by that document or file, so a
// deleted file is refused after the refusals of an issue's artifact and a conversation's, as a
// deleted document is before them (refusesAnyDeleted), and again under the owner's lock (openAsk).
func (s *server) createArtifactAsk(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, refusesAnyDeleted)
	if !ok {
		return
	}
	s.createAskFor(w, r, owner)
}

// listArtifactComments answers an unlinked document's comment list: the same list as an issue's,
// under the same validator and keeping the same answer (answerCommentList), scoped to the one
// document the route names rather than to an issue.
func (s *server) listArtifactComments(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, readsDeleted)
	if !ok {
		return
	}
	s.answerCommentList(w, r, owner, "", r.PathValue("id"))
}

// createArtifactComment answers POST /api/v1/artifacts/{id}/comments: a comment on the project
// document or file the path's {id} names, its body read off the request (writeArtifactComment).
func (s *server) createArtifactComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	artifact, owner, err := s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r, refusesDeleted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input commentInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeArtifactComment(w, r, artifact, owner, input)
}

// writeArtifactComment writes the comment input asks on owner, the project document or file
// artifact (writeComment): the work of POST /api/v1/artifacts/{id}/comments and POST
// /api/v2/artifacts/{id}/comments, once documentOwnerFromRequest refused a deleted document, an
// issue's artifact and a conversation's file. A comment that replies to nothing is keyed by the
// file alone, so a deleted file refuses it, 410 ARTIFACT_DELETED (fileDeletedError), here and
// again under the owner's lock (writeComment); a reply is keyed by the comment or the ask it
// answers, which already hangs on the file and which its delete left as it was, so a deleted
// project file takes it, as it takes an answer or a resolution of its asks.
func (s *server) writeArtifactComment(w http.ResponseWriter, r *http.Request, artifact model.Artifact, owner owner, input commentInput) {
	if input.repliesToNothing() {
		if refusal := fileDeletedError(artifact); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
	}
	s.writeComment(w, r, owner, input)
}

func (s *server) listArtifactEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, readsDeleted)
	if !ok {
		return
	}
	options, err := parseEventListOptions(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events, err := s.readEvents(r.Context(), who, owner, options)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	attachEventTrees(events, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, events)
}
