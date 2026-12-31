//go:build testhooks

package requestkit

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *Server) RouteOwnHandler(route core.ApiRoute) http.HandlerFunc {
	if s.Deps.TestHooks.Enabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

func (s *Server) reportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		stop := context.AfterFunc(r.Context(), func() {
			s.Log().Info(contextEndLine, "method", method, "path", path, "remote", remote)
		})
		defer stop()
		handler(w, r)
	}
}
