package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func (s *server) refuseOwnerlessCommentAfterDecoder(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !requestkit.WritesAComment(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if err := s.OwnerlessRefusalAfterBody(r, r.PathValue("id")); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}
