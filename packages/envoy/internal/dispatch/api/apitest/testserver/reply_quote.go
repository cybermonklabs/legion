//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func CreatedID(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("the write: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}
