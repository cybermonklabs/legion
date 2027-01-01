//go:build basebuild

package main

import (
	"net/http"
	"testing"
)

const agentSession = "ses_restore_approvals_agent"

func asAgentSession(t *testing.T, p *dispatchProcess, method, path string, body map[string]any, status int) httpAnswer {
	t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": agentSession}
	answer := p.send(t, method, path, encodeJSON(t, body), agentBearer())
	if answer.status != status {
		t.Fatalf("the agent's %s %s: %s, want %d", method, path, answer, status)
	}
	return answer
}

func agentUpload(t *testing.T, p *dispatchProcess, issue, name, content string) string {
	t.Helper()
	answer := asAgentSession(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated)
	return uploadedID(t, answer)
}
