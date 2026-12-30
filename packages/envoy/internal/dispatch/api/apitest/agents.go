//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func SessionsListener(t *testing.T, answer string) (url string, calls *atomic.Int32) {
	t.Helper()
	calls = &atomic.Int32{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		_, _ = w.Write([]byte(answer))
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL, calls
}

func RequireEnvoyRefilling(t *testing.T, response *httptest.ResponseRecorder, retryAfter string) {
	t.Helper()
	want := map[string]string{"code": "ENVOY_REFILLING", "error": "The agent list is refilling. Try again in a moment."}
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s, want 503 ENVOY_REFILLING", response.Code, response.Body.String())
	}
	if got := DecodeBody[map[string]string](t, response); !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %v, want %v", got, want)
	}
	if got := response.Header().Get("Retry-After"); got != retryAfter {
		t.Fatalf("Retry-After = %q, want %q", got, retryAfter)
	}
}
