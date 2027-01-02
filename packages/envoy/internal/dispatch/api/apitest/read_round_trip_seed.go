//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func RequireRoundTripSeedResponse(t *testing.T, response *httptest.ResponseRecorder, status int, doing string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", doing, response.Code, response.Body.String(), status)
	}
}

func RoundTripSeedRead[T any](t *testing.T, handler http.Handler, path string) T {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	RequireRoundTripSeedResponse(t, response, http.StatusOK, "seed read-back of "+path)
	return DecodeBody[T](t, response)
}

func RequireSeedCount(t *testing.T, name string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("seed read-back of %s = %d, want %d", name, got, want)
	}
}
