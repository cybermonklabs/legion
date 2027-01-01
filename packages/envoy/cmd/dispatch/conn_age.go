package main

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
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
	if os.Getenv("LEGION_FULL_MARGIN_HEAP_CONTROL") == "1" {
		next := handler
		var retain sync.Once
		var live []byte
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/artifacts/") && strings.HasSuffix(r.URL.Path, "/edits") {
				retain.Do(func() {
					live = make([]byte, 200<<20)
					for i := 0; i < len(live); i += 4096 {
						live[i] = 1
					}
				})
				w.Header().Set("X-Full-Margin-Heap-Control", strconv.Itoa(len(live)))
			}
			next.ServeHTTP(w, r)
		})
	}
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
	return server
}
