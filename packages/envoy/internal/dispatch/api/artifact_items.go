package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) documentOwnerForHandler(w http.ResponseWriter, r *http.Request) (owner, bool) {
	_, documentOwner, err := s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r)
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
	id, err := parseArtifactID(r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var first pgx.Batch
	var artifact model.Artifact
	queueDocumentAskOwner(&first, id, &artifact)
	if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	owner, err := documentItemOwner(r, artifact)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	state, err := parseAskListState(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, _, err := s.readOwnerAskRows(ctx, owner, state)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// At a cut each ask leaves out what the records at the cut do not give of it.
	trees := wantsDisplayTrees(r)
	if err := s.readAskListDetails(ctx, who, askReadPointers(asks), nil, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	reads := shapedAsks(asks, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, reads)
}

// queueDocumentAskOwner reads the row used to validate the owner of the ask list.
func queueDocumentAskOwner(b *pgx.Batch, id string, artifact *model.Artifact) {
	b.Queue(artifactByIDStatement, id).QueryRow(func(row pgx.Row) error {
		var err error
		*artifact, err = scanArtifactOrNotFound(row)
		return err
	})
}

func (s *server) createArtifactAsk(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r)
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
	owner, ok := s.documentOwnerForHandler(w, r)
	if !ok {
		return
	}
	s.answerCommentList(w, r, owner, "", r.PathValue("id"))
}

func (s *server) createArtifactComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r)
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
	owner, ok := s.documentOwnerForHandler(w, r)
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
