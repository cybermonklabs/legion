//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
)

func ReadBlockSchemaRoute(t *testing.T, handler http.Handler) []byte {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/block-schema", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/block-schema status = %d, body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("schema content type = %q, want application/json", got)
	}
	return response.Body.Bytes()
}

func ReadLensKindsRoute(t *testing.T, handler http.Handler) []graphkit.LensKindReadForTest {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/lens-kinds", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/lens-kinds status = %d, body=%s", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[graph.LensKindsReadForTest](t, response)
	if read.Total != len(read.Items) {
		t.Fatalf("GET /api/v2/lens-kinds answered %d of %d kinds, want the catalogue whole", len(read.Items), read.Total)
	}
	return read.Items
}
