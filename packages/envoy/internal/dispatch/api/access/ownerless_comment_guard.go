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
		if refusal := s.OwnerlessRefusal(r.Context(), s.Database(), r.PathValue("id")); refusal != nil {
			s.WriteHandlerError(w, r, core.SharedLayerRefusal(core.CalledRoute(r.Context()), refusal))
			return
		}
		handler(w, r)
	}
}
