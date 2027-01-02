//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func MuteAt(thread string, version any) map[string]any {
	return map[string]any{"items": []map[string]any{{"kind": "thread", "id": thread, "muted": true, "version": version}}}
}

func RequireMuteCount(t *testing.T, handler http.Handler, login string, body map[string]any, want int) {
	t.Helper()
	response := PatchMarksV2(t, handler, login, body)
	if response.Code != http.StatusOK || MarksUpdatedV2(t, response) != want {
		t.Fatalf("mute as %s: status=%d body=%s, want %d changed", login, response.Code, response.Body.String(), want)
	}
}

func Muted(flag *bool) bool { return flag != nil && *flag }
