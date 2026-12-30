//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	AgentHistoryPath      = "/agents/" + PlannerSessionID + "/stream/history"
	AgentHistoryEmptyPage = `{"v":1,"kind":"history","session_id":"` + PlannerSessionID + `","frames":[]}`
)

func RequireHistoryPage(t *testing.T, response *httptest.ResponseRecorder, page string) {
	t.Helper()
	if response.Code != http.StatusOK || response.Body.String() != page {
		t.Fatalf("answered %d %s, want 200 with %q unchanged", response.Code, response.Body, page)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
	if cache := response.Header().Get("Cache-Control"); cache != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", cache)
	}
}
