//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) compactDocument(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.RequireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	artifact, err := core.LoadArtifactRowByID(ctx, s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		w.WriteHeader(http.StatusConflict)
		return
	}
	one, err := hooks.CompactDocument(ctx, artifact.ID)
	if err != nil {
		core.WriteDocumentTestHookError(w, r, err)
		return
	}
	if !one {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
