//go:build testhooks

package apitest

import (
	"bytes"
	"net/http"
	"testing"
)

func DocumentRead(t *testing.T, handler http.Handler, target string) AsOfAnswer {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	return AsOfAnswer{Status: response.Code, Header: response.Header().Clone(), Body: bytes.Clone(response.Body.Bytes())}
}
