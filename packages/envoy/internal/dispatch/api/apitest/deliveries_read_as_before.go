//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func ReadDecoded[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return DecodeBody[T](t, response)
}

// ReadAsBeforeLastSeen is the time that the listener names in its answers about roles, and when a stopped session
// was last seen.
const ReadAsBeforeLastSeen = 1762000000000
