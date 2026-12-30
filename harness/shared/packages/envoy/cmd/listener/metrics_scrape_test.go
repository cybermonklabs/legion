package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func metricsScrape(t *testing.T, handler http.Handler) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /metrics answered %d: %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}
