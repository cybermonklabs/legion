package main

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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

func newHTTPServer(handler http.Handler, now func() time.Time, observer *accesslog.Observer) *http.Server {
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(20 * time.Second))
			maxConnAgeHandler(handler, maxConnAge, now).ServeHTTP(w, r)
		}),
		ConnContext:       connAcceptTime(now),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	base := accesslog.WithCommit(context.Background(), buildCommit)
	if observer != nil {
		base = accesslog.WithObserver(base, observer)
	}
	server.BaseContext = func(net.Listener) context.Context { return base }
	return server
}
