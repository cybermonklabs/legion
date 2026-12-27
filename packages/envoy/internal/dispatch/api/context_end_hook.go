package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc {
	if s.deps.TestHooksEnabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

func (s *server) reportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		stop := onContextEnd(r.Context(), func() {
			s.log().Info(contextEndLine, "method", method, "path", path, "remote", remote)
		})
		defer stop()
		handler(w, r)
	}
}

func onContextEnd(ctx context.Context, callback func()) func() {
	var running duty.Work
	running.Begin(1)
	stop := context.AfterFunc(ctx, func() {
		defer running.Done()
		callback()
	})
	return func() {
		running.Stop()
		if stop() {
			running.Done()
		}
		running.Wait()
	}
}
