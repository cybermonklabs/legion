package delivery

import (
	"net/http"

	"cmp"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"time"
)

func (s *Server) listCIReconcilePasses(w http.ResponseWriter, r *http.Request) {
	passes, err := recentCIPasses(r.Context(), s.Deps.Store.Pool, s.CiPassLiveWindow())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, passes)
}

func (s *Server) CiPassLiveWindow() time.Duration {
	return cmp.Or(s.ProcessLiveWindow, processes.LiveWindow)
}
