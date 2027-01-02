//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ClosedIssueListener(t *testing.T) *envoytest.Envoy {
	t.Helper()
	return envoytest.New(t, envoytest.Live("s1", "planner", "aside", "btw", "steer"))
}

func CloseIssue(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	closed := DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK || !strings.Contains(closed.Body.String(), `"status":"done"`) {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
}

func CloseIssueAt(t *testing.T, handler http.Handler, database *store.Store, key string, closed time.Time) {
	t.Helper()
	CloseIssue(t, handler, key)
	SeedExec(t, database, "the close of "+key, `update issues set closed_at = $2 where key = $1`, key, closed)
}

func AssertRefusedOnClosedIssue(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("%s on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", name, response.Code, response.Body.String())
	}
}
