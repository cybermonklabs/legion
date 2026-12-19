package api

import (
	"errors"
	"go/ast"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// failingFlushWriter is a ResponseWriter whose FlushError returns err, used to verify that every
// flushing ResponseWriter layer in internal/dispatch passes FlushError up to
// http.ResponseController.Flush rather than swallowing it in a plain Flush().
type failingFlushWriter struct {
	*httptest.ResponseRecorder
	err error
}

func (w *failingFlushWriter) FlushError() error { return w.err }

// TestEveryFlushingWriterPassesTheFlushErrorUp reads every non-test Go file under
// internal/dispatch outside testdata (moduleSources) for types declaring a Flush method, holds that
// inventory to the seven ResponseWriter wrappers in the package tree, and verifies that a failing
// inner FlushError reaches http.NewResponseController(w).Flush() through each one.
//
// Base verdict: fails at the base commit (none of the seven writers implements FlushError, so
// http.NewResponseController(w).Flush() calls Flush() and returns nil).
func TestEveryFlushingWriterPassesTheFlushErrorUp(t *testing.T) {
	t.Parallel()
	found := []string{}
	for _, source := range moduleSources(t) {
		path, err := filepath.Rel(moduleRoot, source.path)
		if err != nil {
			t.Fatalf("place %s in the module: %v", source.path, err)
		}
		path = filepath.ToSlash(path)
		if !strings.HasPrefix(path, "internal/dispatch/") || strings.Contains(path, "/testdata/") {
			continue
		}
		for _, decl := range source.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || fn.Name.Name != "Flush" {
				continue
			}
			recv := receiverTypeName(fn.Recv.List[0].Type)
			if recv != "" {
				found = append(found, source.file.Name.Name+"."+recv)
			}
		}
	}
	slices.Sort(found)
	want := []string{
		"accesslog.recorder",
		"api.compressingWriter",
		"api.drainingWriter",
		"api.pastAnswer",
		"api.successorWriter",
		"api.taggingWriter",
		"api.typedWriter",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("types in internal/dispatch with a Flush method = %v, want %v; update this inventory and add FlushError to any new writer", found, want)
	}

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
				}))
				// serveLogged also flushes on return and panics with http.ErrAbortHandler when the
				// inner writer fails; catch that abort so this row isolates the in-handler Flush.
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

func receiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiverTypeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.IndexExpr:
		return receiverTypeName(t.X)
	case *ast.IndexListExpr:
		return receiverTypeName(t.X)
	default:
		return ""
	}
}
