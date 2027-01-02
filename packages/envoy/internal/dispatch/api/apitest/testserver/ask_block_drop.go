//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func RefuseEdit(t *testing.T, handler http.Handler, artifactID string, body map[string]any) apitest.RefusalAnswer {
	t.Helper()
	response := apitest.EditDocument(t, handler, artifactID, body)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("edit %v: status=%d body=%s, want 400", body, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.RefusalAnswer](t, response)
}
