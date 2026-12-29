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
