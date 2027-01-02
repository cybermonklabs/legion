//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (rig *DirectPostRig) AnsweredComment(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a comment at %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
	}
	return response
}
