//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

const MuteRoute = "/api/v2/me/inbox/mute"

func RequireMuteCount(t *testing.T, handler http.Handler, login string, body any, want int) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, MuteRoute, body, login)
	if response.Code != http.StatusOK || DismissedBy(t, response) != want {
		t.Fatalf("mute as %s: status=%d body=%s, want %d changed", login, response.Code, response.Body.String(), want)
	}
}
