package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestThePodReleaseConfirmationAndRecordRoutesAreNotServed(t *testing.T) {
	handler, reads := stateReadServer(testStateToken, Options{})
	live := readState(handler, "/legion/v1/state", readerHeader(testOperatorToken, ""))
	if live.Code != http.StatusOK || reads.Load() != 1 {
		t.Fatalf("authorized state read = %d with %d reads, want 200 with one read", live.Code, reads.Load())
	}
	for _, route := range []string{
		"POST /legion/v1/issues/pod-release-confirmation",
		"GET /legion/v1/issues/pod-release-records",
		"POST /legion/v1/operator/issues/pod-release-confirmation",
		"GET /legion/v1/operator/issues/pod-release-records",
	} {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("Authorization", "Bearer "+testOperatorToken)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, req)
			refusedSaying(t, answer, http.StatusNotFound, "", "no route")
		})
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("the routes that are not served increased state reads to %d, want only the authorized state read", got)
	}
}
