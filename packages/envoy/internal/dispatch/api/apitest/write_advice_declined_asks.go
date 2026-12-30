//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func DeclineTheAsk(t *testing.T, handler http.Handler, askID, note string) {
	t.Helper()
	declined := DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
		"note": note,
	}, "alice")
	if declined.Code != http.StatusOK {
		t.Fatalf("decline ask %s: status=%d body=%s", askID, declined.Code, declined.Body.String())
	}
}
