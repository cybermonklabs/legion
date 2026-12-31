//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// refuseEdit sends ops to the document and returns the refusal's body, failing the test when the
func RefuseEdit(t *testing.T, handler http.Handler, artifactID string, ops []map[string]any) core.ErrorBodyForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": ops, "precondition": apitest.UploadBase(t, handler, artifactID),
	}, "alice")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("edit %v: status=%d body=%s, want 400", ops, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.ErrorBodyForTest](t, response)
}
