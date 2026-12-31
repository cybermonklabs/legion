//go:build testhooks

package accesslog

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

const fieldRequestStartedAt = "request_started_at"

type requestStartKey struct{}

// RecordRequestStart stamps each request at the server's root handler, where dispatchd-test installs
// it. HandlerOn and Refused read the same timestamp.
func RecordRequestStart(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestStartKey{}, time.Now())))
	})
}

func appendRequestStart(attrs []slog.Attr, r *http.Request) []slog.Attr {
	if start, ok := r.Context().Value(requestStartKey{}).(time.Time); ok {
		return append(attrs, slog.String(fieldRequestStartedAt, start.UTC().Format(time.RFC3339Nano)))
	}
	return attrs
}
