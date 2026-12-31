//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
)

func SpecFormReadOf(t *testing.T, handler http.Handler, artifactID string) documents.SpecFormReadForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/spec-form", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the form of %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[documents.SpecFormReadForTest](t, response)
}
