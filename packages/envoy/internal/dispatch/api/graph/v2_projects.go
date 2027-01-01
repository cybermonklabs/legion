package graph

import (
	"errors"

	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	nearCopyCheckMissingRefusal = apicode.Refusal{Condition: apicode.NearCopyCheckMissing, Code: apicode.NearCopyCheckNotFound}
)

func (s *Server) getNearCopyCheckV2(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	id := r.PathValue("id")
	err = pgx.ErrNoRows
	var check model.NearCopyCheck
	if _, parsed := uuid.Parse(id); parsed == nil {
		check, err = readNearCopyCheck(r.Context(), pool, id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.NearCopyCheckNotFound, "no near-copy check has the id "+id)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, check)
}
