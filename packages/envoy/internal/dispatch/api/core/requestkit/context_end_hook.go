//go:build testhooks

package requestkit

import (
	"context"
	"net/http"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *Server) RouteOwnHandler(handler http.HandlerFunc) http.HandlerFunc {
	if s.Deps.TestHooks.Enabled {
		return s.reportsContextEnd(handler)
	}
	return handler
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
