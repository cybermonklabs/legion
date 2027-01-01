//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func AssignIssue(t *testing.T, handler http.Handler, key, login string) {
	t.Helper()
	assignee := any(nil)
	if login != "" {
		assignee = login
	}
	ChangeIssue(t, handler, key, map[string]any{"assignee": assignee}, "alice")
}

func SetIssuePriority(t *testing.T, handler http.Handler, key string, priority int) {
	t.Helper()
	ChangeIssue(t, handler, key, map[string]any{"priority": priority}, "alice")
}

func AgentThread(t *testing.T, handler http.Handler, delivery, body, reply string) (root, answer model.Message) {
	t.Helper()
	created := PostAgentMessage(t, handler, "s1", map[string]any{"body": body, "delivery": delivery}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("send %s %q: status=%d body=%s", delivery, body, created.Code, created.Body.String())
	}
	root = DecodeBody[model.Message](t, created)
	replied := ReplyTo(t, handler, root.ID, reply)
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to %q: status=%d body=%s", body, replied.Code, replied.Body.String())
	}
	return root, DecodeBody[model.Message](t, replied)
}
