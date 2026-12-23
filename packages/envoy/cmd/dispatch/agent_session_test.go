//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go.

package main

import (
	"net/http"
	"testing"
)

// agentSession is the agent's session whose writes the basebuild tests make through the shared
// agent bearer.
const agentSession = "ses_restore_approvals_agent"

// asAgentSession sends body, a write the agent's session makes through the shared agent bearer,
// naming that session as its actor, to p, and fails unless p answers status.
func asAgentSession(t *testing.T, p *dispatchProcess, method, path string, body map[string]any, status int) httpAnswer {
	t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": agentSession}
	answer := p.send(t, method, path, encodeJSON(t, body), agentBearer())
	if answer.status != status {
		t.Fatalf("the agent's %s %s: %s, want %d", method, path, answer, status)
	}
	return answer
}

// agentUpload uploads content as the document name of issue, as the agent's session, and answers
// its id.
func agentUpload(t *testing.T, p *dispatchProcess, issue, name, content string) string {
	t.Helper()
	answer := asAgentSession(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": name, "content": content}, http.StatusCreated)
	return uploadedID(t, answer)
}
