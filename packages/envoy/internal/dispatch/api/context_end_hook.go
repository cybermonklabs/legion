package api

import (
	"context"
	"net/http"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *server) reportsContextEndLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if s.deps.TestHooksEnabled {
		return s.reportsContextEnd(next)
	}
	return next
}

func (s *server) reportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		stop := context.AfterFunc(r.Context(), func() {
			s.log().Info(contextEndLine, "method", method, "path", path, "remote", remote)
		})
		defer stop()
		handler(w, r)
	}
}
