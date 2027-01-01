//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func InvocationRequest(t *testing.T, handler http.Handler, method, target string, body any, login, id, digest, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := JsonRequest(t, method, target, body, nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if id != "" {
		request.Header.Set("Dispatch-Invocation-Id", id)
	}
	if digest != "" {
		request.Header.Set("Dispatch-Invocation-Digest", digest)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
