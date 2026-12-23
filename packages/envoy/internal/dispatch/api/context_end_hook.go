//go:build testhooks

package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// contextEndLine is the line a server under Deps.TestHooks.Enabled writes when a request's context
// ends while its route's handler still runs (reportsContextEnd).
const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

// routeOwnHandler is route's handler as routeLayers puts every layer around it: under
// Deps.TestHooks.Enabled, the handler that reports its context's end (reportsContextEnd), and on
// every other server route.Handler itself, so a server without test hooks serves the handler as
// it is. The production build's twin answers route.Handler.
func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc {
	if s.deps.TestHooks.Enabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

// reportsContextEnd is handler, which writes contextEndLine, with the request's method, path and
// remote address and the listener sends the handler has in flight, once the context handler is
// given ends before handler returns. A process test waits for that line to know that the server
// has had a client's cancellation: the server learns of a closed connection on a goroutine of its
// own, and nothing else it does shows that moment while the handler still runs.
//
// The context is the one routeLayers hands the route's own handler, which is not always the
// request's. A keyed write's layer serves its handler on context.WithoutCancel of the request's,
// bounded by the keyed run's limit (keyedWrites), so for a keyed write the line comes when that
// limit ends and never when its client goes. A read of several records serves each one through
// routeLayers (reference_reads.go), so one cut there writes a line for each record still read.
//
// The handler runs on a child of that context of this function's own, which carries a
// dispatchenvoy.SendRecorder; the listener client of a test-hooked server lists in it every send
// made on a context made from the child (dispatchenvoy.WithSendRecorder, testHookEnvoyOptions). When this function's
// goroutine runs, that context has ended, and that end cancels its children, the child among them,
// in the same call as it starts the goroutine, in no fixed order. So the goroutine cancels the
// child itself before it reads the recorder: a send made on a context the standard library derived
// from the child is named ended, and a send whose settle runs on such a context fails at its
// settle; a send made on context.WithoutCancel of it is named live. A send linked to that context
// in any other way - a context.AfterFunc, or a detached context something cancels later - can
// still read live, and a send made on a context not made from it, such as the mention sender's
// own, is not named at all.
func (s *server) reportsContextEnd(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, path, remote := r.Method, r.URL.Path, r.RemoteAddr
		recorder := new(dispatchenvoy.SendRecorder)
		ctx, cancel := context.WithCancel(dispatchenvoy.RecordSendsIn(r.Context(), recorder))
		stop := context.AfterFunc(r.Context(), func() {
			cancel()
			s.log().Info(contextEndLine, "method", method, "path", path, "remote", remote, sendsAttr(recorder.Sends()))
		})
		defer func() {
			stop()
			cancel()
		}()
		handler(w, r.WithContext(ctx))
	}
}

// sendsAttr is the line's group "sends" of the sends listed, each under its idempotency key. A
// cancelled context is what a request's end does to a send, so it reads "ended"; a context that
// ended another way, such as a deadline of its own, reads as its error, so that a reader does not
// take that end for the request's.
func sendsAttr(sends []dispatchenvoy.RecordedSend) slog.Attr {
	attrs := make([]any, len(sends))
	for i, send := range sends {
		state := "live"
		switch {
		case errors.Is(send.Err, context.Canceled):
			state = "ended"
		case send.Err != nil:
			state = send.Err.Error()
		}
		attrs[i] = slog.String(send.Key, state)
	}
	return slog.Group("sends", attrs...)
}

// testHookEnvoyOptions are the listener client's options a test-hooked server adds (NewDeps):
// with input.TestHooks.Enabled, the client lists each send in the SendRecorder its context
// carries (dispatchenvoy.WithSendRecorder), which reportsContextEnd reads. The production build's
// twin adds none.
func testHookEnvoyOptions(input DepsInput) []dispatchenvoy.Option {
	if !input.TestHooks.Enabled {
		return nil
	}
	return []dispatchenvoy.Option{dispatchenvoy.WithSendRecorder()}
}
