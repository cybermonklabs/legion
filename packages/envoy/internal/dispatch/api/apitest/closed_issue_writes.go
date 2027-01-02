//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func ClosedIssueListener(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	return ClosedIssueListenerOn(t, time.Now)
}

func ClosedIssueListenerOn(t *testing.T, now func() time.Time) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}]`
	var sends atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			WriteSessionRecordAt(t, w, sessions, "s1", now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
			if r.URL.Path == "/v1/messages/send/routine-v1" {
				w.Header().Set("Envoy-Routine-Delivery", "1")
			}
			sends.Add(1)
			_, _ = w.Write([]byte(`{"event_id":"closed-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, &sends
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
