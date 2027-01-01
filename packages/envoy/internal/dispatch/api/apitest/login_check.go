//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func PressedAs(t *testing.T, handler http.Handler, method, target string, body any, caller string, pressed *string, key string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	switch caller {
	case "":
	case "agent-token":
		request.Header.Set("Authorization", "Bearer agent-token")
	default:
		request.Header.Set("X-Dispatch-User", caller)
	}
	if pressed != nil {
		request.Header.Set(contracts.DispatchLoginHeader, *pressed)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
