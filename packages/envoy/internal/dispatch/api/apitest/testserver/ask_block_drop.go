//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func RefuseEdit(t *testing.T, handler http.Handler, artifactID string, ops []map[string]any) routing.ErrorBody {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": ops,
	}, "alice")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("edit %v: status=%d body=%s, want 400", ops, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[routing.ErrorBody](t, response)
}
