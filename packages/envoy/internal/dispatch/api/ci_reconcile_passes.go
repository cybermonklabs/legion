package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) listCIReconcilePasses(w http.ResponseWriter, r *http.Request) {
	passes, err := recentCIPasses(r.Context(), s.Deps.Store.Pool, s.CiPassLiveWindow())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, ciPassesFor(r.Context(), passes))
}
