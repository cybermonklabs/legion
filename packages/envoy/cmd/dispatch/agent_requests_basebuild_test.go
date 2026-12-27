//go:build basebuild

package main

import (
	"net/http"
	"strings"
	"testing"
)

const restoreSession = "ses_restore_approvals_agent"

func restoreAsk(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n\n- First: The first way.\n- Second: The second way.\n:::\n"
}

func asAgentSession(t *testing.T, p *dispatchProcess, method, path string, body map[string]any, status int) httpAnswer {
	t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": restoreSession}
	answer := p.send(t, method, path, encodeJSON(t, body), agentBearer())
	if answer.status != status {
		t.Fatalf("the agent's %s %s: %s, want %d", method, path, answer, status)
	}
	return answer
}

func agentEdits(t *testing.T, p *dispatchProcess, document string, ops ...map[string]string) {
	t.Helper()
	asAgentSession(t, p, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{"ops": ops}, http.StatusOK)
}

func agentUpload(t *testing.T, p *dispatchProcess, issue, name, content string) string {
	t.Helper()
	answer := asAgentSession(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated)
	return uploadedID(t, answer)
}

func restoreLine(t *testing.T, out, issue string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "restore-answered-asks: issue="+issue+" ") {
			return line
		}
	}
	t.Fatalf("the restore printed no line for %s:\n%s", issue, out)
	return ""
}
