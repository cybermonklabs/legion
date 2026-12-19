package api

import (
	"context"
	"net/http"
)

// contextEndLine is the line a server under Deps.TestHooksEnabled writes when a request's context
// ends while its route's handler still runs (reportsContextEnd).
const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

// routeOwnHandler is route's handler as routeLayers puts every layer around it: under
// Deps.TestHooksEnabled, the handler that reports its context's end (reportsContextEnd), and on
// every other server route.Handler itself, so a server without test hooks serves the handler as
// it is.
func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc {
	if s.deps.TestHooksEnabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

// reportsContextEnd is handler, which writes contextEndLine, with the request's method, path and
// remote address, once the context handler is given ends before handler returns. A process test
// waits for that line to know that the server has had a client's cancellation: the server learns
// of a closed connection on a goroutine of its own, and nothing else it does shows that moment
// while the handler still runs. A send made on the handler's own context, rather than on
// context.WithoutCancel of it, has its context ended by then: the context closes its own done
// channel before it starts this function's goroutine.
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
