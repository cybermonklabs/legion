//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

func ReadDecoded[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return DecodeBody[T](t, response)
}

const ReadAsBeforeLastSeen = 1762000000000

func ReadAsBeforeLiveRow(id, title string, capabilities []string) map[string]any {
	return map[string]any{
		"session_id": id, "title": title, "machine_id": "m1", "host": "m1",
		"capabilities": capabilities, "topics": []string{}, "roles": []string{},
		"last_seen": ReadAsBeforeLastSeen, "state": envoy.StateLive,
	}
}
