//go:build testhooks

package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

const contextEndLine = "dispatch: test hook: a request's context ended while its handler ran"

func (s *server) routeOwnHandler(route apiRoute) http.HandlerFunc {
	if s.deps.TestHooks.Enabled {
		return s.reportsContextEnd(route.Handler)
	}
	return route.Handler
}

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

func testHookEnvoyOptions(input DepsInput) []dispatchenvoy.Option {
	if !input.TestHooks.Enabled {
		return nil
	}
	return []dispatchenvoy.Option{dispatchenvoy.WithSendRecorder()}
}
