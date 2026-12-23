package api

import (
	"context"
	"net/http"
)

// contextEndLine is the line a server under Deps.TestHooksEnabled writes when a request's context
// ends while its route's handler still runs (reportsContextEnd).
const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

// routeOwnHandler is route's handler as routeLayers puts every layer around it: route.Handler with
// the route's test hooks (testRouteHooks), and under Deps.TestHooksEnabled the handler that reports
// its context's end around that (reportsContextEnd), so a server without test hooks serves the
// handler as it is.
func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc {
	handler := s.testRouteHooks(route, route.Handler)
	if s.deps.TestHooksEnabled {
		return s.reportsContextEnd(handler)
	}
	return handler
}

// reportsContextEnd is handler, which writes contextEndLine, with the request's method, path and
// remote address, once the context handler is given ends before handler returns. A process test
// waits for that line to know that the server has had a client's cancellation: the server learns
// of a closed connection on a goroutine of its own, and nothing else it does shows that moment
// while the handler still runs.
//
// The context is the one routeLayers hands the route's own handler, which is not always the
// request's. A keyed write's layer serves its handler on context.WithoutCancel of the request's,
// bounded by the keyed run's limit (keyedWrites), so for a keyed write the line comes when that
// limit ends and never when its client goes. A read of several records serves each one through
// routeLayers (reference_reads.go), so one cut there writes a line for each record still read.
//
// The line names no listener send. No request sends a delivery itself: its write commits a
// delivery intent, and the outbox's relay sends it on a context of its own (relay_intent.go). The
// one listener send a request makes on its own context is a definition's side question
// (sendSideQuestion, which sends a system frame), and no test cuts that request.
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
