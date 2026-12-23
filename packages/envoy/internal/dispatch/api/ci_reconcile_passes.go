package api

import (
	"cmp"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

func (s *server) listCIReconcilePasses(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	passes, err := cireconcile.RecentPasses(r.Context(), s.deps.Store.Pool, s.ciPassLiveWindow())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, passes)
}

func (s *server) ciPassLiveWindow() time.Duration {
	return cmp.Or(s.processLiveWindow, processes.LiveWindow)
}
