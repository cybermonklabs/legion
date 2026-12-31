//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func FollowerSessions(followers []model.AskFollower) []string {
	ids := make([]string, 0, len(followers))
	for _, follower := range followers {
		ids = append(ids, follower.SessionID)
	}
	return ids
}

func ReplyToAskAs(t *testing.T, handler http.Handler, issueKey, askID, sessionID, body string) {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":   body,
		"ask_id": askID,
		"actor":  map[string]any{"kind": "session", "id": sessionID},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("reply to ask: status=%d body=%s", response.Code, response.Body.String())
	}
}

func AskSessionsOf(t *testing.T, payload map[string]any) ([]string, bool) {
	t.Helper()
	value, present := payload["ask_sessions"]
	if !present {
		return nil, false
	}
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("ask_sessions = %#v, want a list", value)
	}
	sessions := make([]string, 0, len(list))
	for _, session := range list {
		id, ok := session.(string)
		if !ok {
			t.Fatalf("ask_sessions = %#v, want session ids", value)
		}
		sessions = append(sessions, id)
	}
	return sessions, true
}
