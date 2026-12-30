package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) documentOwnerForHandler(w http.ResponseWriter, r *http.Request, deleted core.DeletedDocument) (core.Owner, bool) {
	_, documentOwner, err := s.documentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, deleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.Owner{}, false
	}
	return documentOwner, true
}

func queueDocumentAskOwner(b *pgx.Batch, r *http.Request) (string, error) {
	id, err := core.SeenArtifactID(r.Context(), r.PathValue("id"))
	if err != nil {
		return "", err
	}
	b.Queue(core.ArtifactByIDStatement, id).QueryRow(func(row pgx.Row) error {
		artifact, err := core.ScanArtifactOrNotFound(row)
		if err != nil {
			return err
		}
		return core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact)
	})
	return id, nil
}

func (s *server) listArtifactComments(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, core.ReadsDeleted)
	if !ok {
		return
	}
	s.AnswerCommentList(w, r, who, owner, "", r.PathValue("id"))
}

func (s *server) createArtifactComment(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.documentOwnerForHandler(w, r, core.RefusesDeleted)
	if !ok {
		return
	}
	s.CreateCommentFor(w, r, owner)
}

func (s *server) listArtifactEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	owner, ok := s.documentOwnerForHandler(w, r, core.ReadsDeleted)
	if !ok {
		return
	}
	options, err := core.ParseEventListOptions(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events, err := s.ReadEvents(r.Context(), who, owner, options)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	if _, limited := core.RestrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	routing.WriteJSON(w, http.StatusOK, core.ScopedEvents(events))
}
