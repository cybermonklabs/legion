package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) listCIReconcilePasses(w http.ResponseWriter, r *http.Request) {
	passes, err := recentCIPasses(r.Context(), s.Deps.Store.Pool, s.CiPassLiveWindow())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, passes)
}
