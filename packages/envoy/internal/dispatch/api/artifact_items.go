package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *server) documentOwnerForHandler(w http.ResponseWriter, r *http.Request, deleted core.DeletedDocument) (core.Owner, bool) {
	_, documentOwner, err := s.documentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, deleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.Owner{}, false
	}
	return documentOwner, true
}

func (s *server) listArtifactAsks(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var first pgx.Batch
	id, err := queueDocumentAskOwner(&first, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &first).Close(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	state, err := core.ParseAskListState(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reads, _, err := core.PrepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) ([]core.ShapedAsk, error) {
		asks, _, err := s.ReadOwnerAskRows(ctx, who, core.DocumentOwner(id), state)
		if err != nil {
			return nil, err
		}
		trees := core.WantsDisplayTrees(r)
		if err := s.ReadAskListDetails(ctx, nil, who, core.AskReadPointers(asks), nil, trees); err != nil {
			return nil, err
		}
		reader := s.ReadDisplayTrees(ctx, trees)
		reads := shapedAsks(asks, reader)
		reader.Resolve()
		return reads, nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, reads)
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

func (s *server) createArtifactAsk(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.documentOwnerForHandler(w, r, core.RefusesDeleted)
	if !ok {
		return
	}
	s.CreateAskFor(w, r, owner)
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
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	if _, limited := core.RestrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	core.WriteJSON(w, http.StatusOK, core.ScopedEvents(events))
}
