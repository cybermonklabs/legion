package graph

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) getNearCopyCheck(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "near_copy_check", apicode.NearCopyCheckIDInput) {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	check, err := readNearCopyCheck(r.Context(), pool, id)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.NearCopyCheckNotFound, "near-copy check "+id+" not found")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, check)
}

func readNearCopyCheck(ctx context.Context, q store.Queryer, id string) (model.NearCopyCheck, error) {
	var checks [1]model.NearCopyCheck
	err := core.ScanNearCopyCheck(q.QueryRow(ctx, `
		select `+core.NearCopyCheckColumns+`, spec from near_copy_checks where id = $1::uuid
	`, id), &checks[0])
	if err != nil {
		return model.NearCopyCheck{}, err
	}
	if !core.ProjectSeen(ctx)(checks[0].Project) {
		return model.NearCopyCheck{}, pgx.ErrNoRows
	}
	if err := core.ProjectNearCopyParents(ctx, q, checks[:]); err != nil {
		return model.NearCopyCheck{}, err
	}
	return checks[0], nil
}
