package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type failingFlushWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (w *failingFlushWriter) FlushError() error { return w.err }

// TestEveryFlushingWriterPassesTheFlushErrorUp verifies that a failing inner FlushError reaches
// http.NewResponseController(w).Flush() through each ResponseWriter wrapper of
// internal/dispatch. The code rule flusherror (internal/lint/flusherror) reports a writer that
// flushes with no FlushError; each writer that has one gets a case here.
//
// Base verdict: fails at the base commit (none of the seven writers implements FlushError, so
// http.NewResponseController(w).Flush() calls Flush() and returns nil).
func TestEveryFlushingWriterPassesTheFlushErrorUp(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("flush failed on the connection")
	cases := []struct {
		name  string
		flush func(t *testing.T, inner *failingFlushWriter) error
	}{
		{
			name: "accesslog.recorder",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				var got error
				req := httptest.NewRequest(http.MethodGet, "/test", nil)
				handler := accesslog.Handler("/test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					got = http.NewResponseController(w).Flush()
				}), nil)
				func() {
					defer func() {
						if r := recover(); r != nil && r != http.ErrAbortHandler {
							panic(r)
						}
					}()
					handler.ServeHTTP(inner, req)
				}()
				return got
			},
		},
		{
			name: "api.pastAnswer",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &pastAnswer{ResponseWriter: inner, route: "GET /test", cut: asof.Cut{}}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.drainingWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &drainingWriter{ResponseWriter: inner, body: &drainedBody{ended: true}}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.typedWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &typedWriter{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.compressingWriter (uncompressed)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &compressingWriter{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.compressingWriter (gzipped)",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				w := &compressingWriter{ResponseWriter: inner}
				w.Header().Set("Content-Type", "application/json")
				payload := make([]byte, compressibleMinimum+64)
				for i := range payload {
					payload[i] = 'a'
				}
				if _, err := w.Write(payload); err != nil {
					t.Fatalf("write compressible payload: %v", err)
				}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.successorWriter",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &successorWriter{ResponseWriter: inner, linked: true}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.taggingWriter (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &taggingWriter{ResponseWriter: inner}
				w.Header().Set("Content-Type", "text/event-stream")
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.invocationRefusalWriter (passing its answer through)",
			flush: func(_ *testing.T, inner *failingFlushWriter) error {
				w := &invocationRefusalWriter{ResponseWriter: inner}
				return http.NewResponseController(w).Flush()
			},
		},
		{
			name: "api.invocationRefusalWriter (holding a refusal)",
			flush: func(t *testing.T, inner *failingFlushWriter) error {
				t.Helper()
				w := &invocationRefusalWriter{ResponseWriter: inner}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				if _, err := w.Write([]byte(`{"code":"KEY_REUSED"}`)); err != nil {
					t.Fatalf("write the refusal: %v", err)
				}
				if !w.holding {
					t.Fatal("the refusal is not held before the flush")
				}
				return http.NewResponseController(w).Flush()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inner := &failingFlushWriter{ResponseRecorder: httptest.NewRecorder(), err: sentinel}
			got := tc.flush(t, inner)
			if !errors.Is(got, sentinel) {
				t.Fatalf("%s: http.NewResponseController(w).Flush() = %v, want %v", tc.name, got, sentinel)
			}
		})
	}
}
