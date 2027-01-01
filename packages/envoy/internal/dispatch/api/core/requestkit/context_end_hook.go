//go:build testhooks

package requestkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *Server) RouteOwnHandler(handler http.HandlerFunc) http.HandlerFunc {
	if s.Deps.TestHooks.Enabled {
		return s.ReportsContextEnd(handler)
	}
	return handler
}

func (s *Server) ReportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		stop := core.OnContextEnd(r.Context(), func() {
			s.Log().Info(contextEndLine, "method", method, "path", path, "remote", remote)
		})
		defer stop()
		handler(w, r)
	}
}
