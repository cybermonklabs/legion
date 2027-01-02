package inbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"

	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) getDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	document, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := model.DocumentRead{ArtifactID: document.ID}
	var version *int
	var at *time.Time
	err = s.Deps.Store.Pool.QueryRow(r.Context(), `
		select version, read_at from user_document_reads where login = $1 and artifact_id = $2::uuid
	`, model.CanonicalLogin(actor.ID), document.ID).Scan(&version, &at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, err)
		return
	}
	read.Version, read.ReadAt = version, at
	routing.WriteJSON(w, http.StatusOK, read)
}

type documentReadInput struct {
	Version *int `json:"version" required:"true"`
}

func (s *Server) putDocumentRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input documentReadInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Version == nil || *input.Version < 0 || !core.FitsIntegerColumn(*input.Version) {
		core.WriteError(w, r, apicode.InvalidState, fmt.Sprintf("version must be a whole number from 0 to %d", core.MaxIntegerColumn))
		return
	}
	document, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var read model.DocumentRead
	if err := pgx.BeginFunc(r.Context(), s.Deps.Store.Pool, func(tx pgx.Tx) (err error) {
		read, err = marks.ReadDocument(r.Context(), tx, model.CanonicalLogin(actor.ID), document.ID, *input.Version)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}
