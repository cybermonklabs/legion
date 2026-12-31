package delivery

import (
	"net/http"


	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) listCIReconcilePasses(w http.ResponseWriter, r *http.Request) {
	passes, err := recentCIPasses(r.Context(), s.Deps.Store.Pool, s.CiPassLiveWindow())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, passes)
}
