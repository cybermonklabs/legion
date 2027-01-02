//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func KeyedAnswerTargetRequest(t *testing.T, handler http.Handler, path string, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := RigRequest(t, http.MethodPost, path, body, "Authorization", "Bearer agent-token")
	request.Header.Set("Idempotency-Key", key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func RequireStoredAnswerTarget(t *testing.T, what string, message model.Message, id, target string) {
	t.Helper()
	if message.ID != id || target == "" && message.Target != nil || target != "" && (message.Target == nil || *message.Target != target) {
		t.Errorf("%s = id %s target %v, want id %s target %q", what, message.ID, message.Target, id, target)
	}
}
