package inbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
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
		read, err = writeDocumentRead(r.Context(), tx, model.CanonicalLogin(actor.ID), document.ID, *input.Version)
		return err
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

func writeDocumentRead(ctx context.Context, q core.Queryer, login, artifactID string, version int) (model.DocumentRead, error) {
	read := model.DocumentRead{ArtifactID: artifactID}
	var stored int
	var at time.Time
	if err := q.QueryRow(ctx, `
		insert into user_document_reads (login, artifact_id, version) values ($1, $2::uuid, $3)
		on conflict (login, artifact_id) do update set version = excluded.version, read_at = now()
		returning version, read_at
	`, login, artifactID, version).Scan(&stored, &at); err != nil {
		return model.DocumentRead{}, err
	}
	read.Version, read.ReadAt = &stored, &at
	return read, nil
}
