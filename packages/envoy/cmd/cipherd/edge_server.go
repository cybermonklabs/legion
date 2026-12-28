package main

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const edgeRequestMessage = "broker: edge request"

const edgeForwardedForHeader = "X-Forwarded-For"

const edgeIdleTimeout = 620 * time.Second

func newEdgeServer(mux http.Handler, answers *metrics.Counter, log *slog.Logger, apiServer *http.Server) *http.Server {
	return &http.Server{
		Handler:           edgeHandler(mux, answers, log),
		ReadHeaderTimeout: apiServer.ReadHeaderTimeout,
		ReadTimeout:       apiServer.ReadTimeout,
		WriteTimeout:      apiServer.WriteTimeout,
		IdleTimeout:       edgeIdleTimeout,
	}
}

func edgeHandler(mux http.Handler, answers *metrics.Counter, log *slog.Logger) http.Handler {
	return edgeAccessLog(withRequestDeadline(answer.EdgeMiddleware(mux, answers), requestDeadline), log)
}

func edgeAccessLog(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered := &edgeAnswer{ResponseWriter: w}
		completed := false
		defer func() { answered.log(log, r, !completed) }()
		next.ServeHTTP(answered, r)
		completed = true
	})
}

type edgeAnswer struct {
	http.ResponseWriter
	status int
}

func (a *edgeAnswer) WriteHeader(status int) {
	if a.status == 0 && (status >= http.StatusOK || status == http.StatusSwitchingProtocols) {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *edgeAnswer) Flush() {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if flusher, ok := a.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (a *edgeAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *edgeAnswer) log(log *slog.Logger, r *http.Request, aborted bool) {
	status := a.status
	if status == 0 {
		status = http.StatusOK
		if aborted {
			status = http.StatusInternalServerError
		}
	}
	fields := []any{
		"method", answer.Clip(r.Method),
		"path", answer.Clip(r.URL.EscapedPath()),
		"protocol", r.Proto,
		"status", status,
		"user_agent", answer.Clip(r.UserAgent()),
		"x_forwarded_for", clipTail(strings.Join(r.Header.Values(edgeForwardedForHeader), ", ")),
	}
	if aborted {
		fields = append(fields, "aborted", true)
	}
	log.Info(edgeRequestMessage, fields...)
}

func clipTail(text string) string {
	if len(text) <= answer.FieldBytes {
		return text
	}
	return strings.ToValidUTF8(text[len(text)-answer.FieldBytes:], "")
}
