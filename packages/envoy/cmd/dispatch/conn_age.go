package main

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/serviceend"
)

const maxConnAge = 60 * time.Second

type connAcceptTimeKey struct{}

func connAcceptTime(now func() time.Time) func(ctx context.Context, c net.Conn) context.Context {
	return func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, connAcceptTimeKey{}, now())
	}
}

func maxConnAgeHandler(next http.Handler, maxAge time.Duration, now func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if accepted, ok := r.Context().Value(connAcceptTimeKey{}).(time.Time); ok &&
			now().Sub(accepted) >= maxAge {
			w.Header().Set("Connection", "close")
		}
		next.ServeHTTP(w, r)
	})
}

func newHTTPServer(handler http.Handler, observer *accesslog.Observer, answers httpanswer.Options) *http.Server {
	answers.Clock = cmp.Or[clock.Clock](answers.Clock, clock.Real())
	server := &http.Server{
		Handler:           httpanswer.Wrap(maxConnAgeHandler(handler, maxConnAge, answers.Clock.Now), answers),
		ConnContext:       connAcceptTime(answers.Clock.Now),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	base := accesslog.WithCommit(context.Background(), buildCommit)
	if observer != nil {
		base = accesslog.WithObserver(base, observer)
	}
	server.BaseContext = func(net.Listener) context.Context { return base }
	serviceend.CutsEnded(server)
	return server
}
