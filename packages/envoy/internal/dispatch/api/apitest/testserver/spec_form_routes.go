//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func SpecFormReadOf(t *testing.T, handler http.Handler, artifactID string) api.SpecFormReadForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/spec-form", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the form of %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[api.SpecFormReadForTest](t, response)
}
