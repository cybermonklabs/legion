package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) documentOwnerForHandler(w http.ResponseWriter, r *http.Request, deleted deletedDocument) (owner, bool) {
	_, documentOwner, err := s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r, deleted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return owner{}, false
	}
	return documentOwner, true
}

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

func (s *server) listArtifactComments(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, readsDeleted)
	if !ok {
		return
	}
	s.answerCommentList(w, r, who, owner, "", r.PathValue("id"))
}

func (s *server) createArtifactComment(w http.ResponseWriter, r *http.Request) {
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
	reader := s.readDisplayTrees(r.Context(), texttrees.Wanted(r))
	attachEventTrees(events, reader)
	reader.Resolve()
	if _, limited := restrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	WriteJSON(w, http.StatusOK, scopedEvents(events))
}
