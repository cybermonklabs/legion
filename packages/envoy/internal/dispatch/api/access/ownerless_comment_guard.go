package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) RefuseOwnerlessComment(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || route.IDs.Kind != "comment" {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		var q core.Queryer
		if s.Deps.Store != nil {
			q = s.Deps.Store.Pool
		}
		if refusal := s.OwnerlessRefusal(r.Context(), q, r.PathValue("id")); refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}
