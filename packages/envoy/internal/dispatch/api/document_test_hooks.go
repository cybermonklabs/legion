//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

func (s *server) compactDocument(w http.ResponseWriter, r *http.Request) {
	hooks, ok := documentkit.Of(s.Server).RequireDocumentTestHooks(w, r)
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
		documentkit.WriteDocumentTestHookError(w, r, err)
		return
	}
	if !one {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
