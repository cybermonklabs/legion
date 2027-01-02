//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func KeyedSend(t *testing.T, handler http.Handler, method, target string, body map[string]any) func(string) *httptest.ResponseRecorder {
	return func(key string) *httptest.ResponseRecorder {
		return KeyedRequest(t, handler, method, target, body, "alice", key)
	}
}
