//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// RequireSchemaOvertook requires the retryable answer of a request that two block schema installs
// overtook: 503 DOC_SERVICE_UNAVAILABLE in the words of want.
func RequireSchemaOvertook(t *testing.T, what string, response *httptest.ResponseRecorder, want error) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s two installs overtook answered %d %s, want 503 DOC_SERVICE_UNAVAILABLE", what, response.Code, response.Body.String())
	}
	if refusal := DecodeBody[RefusalAnswer](t, response); refusal.Code != "DOC_SERVICE_UNAVAILABLE" || refusal.Error != want.Error() {
		t.Fatalf("%s two installs overtook is refused %+v, want DOC_SERVICE_UNAVAILABLE %q", what, refusal, want)
	}
}
