//go:build testhooks

package conversationstest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func RefusedAsDeleted(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusConflict || code != "POST_DELETED" {
		t.Fatalf("%s on a deleted post: status=%d body=%s, want 409 POST_DELETED",
			name, response.Code, response.Body.String())
	}
}
