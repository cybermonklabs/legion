package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"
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
	ctx := r.Context()
	var first pgx.Batch
	id, err := queueDocumentAskOwner(&first, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	state, err := parseAskListState(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, _, err := s.readOwnerAskRows(ctx, documentOwner(id), state)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// At a cut each ask leaves out what the records at the cut do not give of it.
	trees := wantsDisplayTrees(r)
	if err := s.readAskListDetails(ctx, nil, who, askReadPointers(asks), nil, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	reads := shapedAsks(asks, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, reads)
}

// queueDocumentAskOwner queues the read of the document r's path names by its id, deleted or not,
// which refuses one that is no project document (refuseNoProjectDocument), as
// documentOwnerFromRequest refuses it for a read, and answers the id. It refuses the id first as
// loadArtifactRowByID does (seenArtifactID), queueing nothing, so no statement naming a document
// hidden from the request's caller is sent.
func queueDocumentAskOwner(b *pgx.Batch, r *http.Request) (string, error) {
	id, err := seenArtifactID(r.Context(), r.PathValue("id"))
	if err != nil {
		return "", err
	}
	b.Queue(artifactByIDStatement, id).QueryRow(func(row pgx.Row) error {
		artifact, err := scanArtifactOrNotFound(row)
		if err != nil {
			return err
		}
		return refuseNoProjectDocument(r, artifact)
	})
	return id, nil
}

func (s *server) createArtifactAsk(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, refusesDeleted)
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

func (s *server) createArtifactComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, refusesDeleted)
	if !ok {
		return
	}
	s.createCommentFor(w, r, owner)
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
