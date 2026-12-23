package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestStatusSaysWhoseRequestItIs checks the requester details printed by status. Older brokers
// omit the fields and print none of these lines (as covered by the status rows in main_test.go).
func TestStatusSaysWhoseRequestItIs(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (forgedBroker and the
	// session variables below, t.Setenv).
	const legacy, displayed = "legacy\u200b", `"legacy\u200b"`
	for _, c := range []struct {
		name, session, state, display, label string
		escaped                              bool
	}{
		{"this session's", "session-a", "pending", "session-a", "this session", false},
		{"a different process id, pending", "session-b", "pending", "session-a", "differs from this process's session id", false},
		{"a different process id, decided", "session-b", "granted", "session-a", "differs from this process's session id", false},
		{"a process that names no session", "", "pending", "session-a", "this process names no session id", false},
		{"literal id collides with display", displayed, "pending", displayed, "differs from this process's session id", true},
		{"exact legacy id", legacy, "pending", displayed, "this session", true},
		{"literal id stored as written", displayed, "pending", displayed, "this session", false},
		{"malformed escaped id", "session-a", "pending", "session-a", "differs from this process's session id", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			forgedBroker(t, map[string]any{"GET /v1/requests/": map[string]any{
				"state": c.state, "session_id": c.display, "session_id_escaped": c.escaped, "reason": "renew the approvals token",
				"secrets": []any{map[string]any{"name": "GITHUB_TOKEN", "decision": "approval"}, map[string]any{"name": "AUTO_TOKEN", "decision": "automatic"}},
			}})
			t.Setenv("OMP_SESSION_ID", c.session)
			for _, name := range []string{"ENVOY_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"} {
				t.Setenv(name, "")
			}
			var stdout, stderr bytes.Buffer
			if code := run([]string{"status", "req-1"}, &stdout, &stderr); code != 0 {
				t.Fatalf("status = %d (stderr %q), want 0", code, stderr.String())
			}
			for _, want := range []string{"session: " + c.display + " (" + c.label + ")\n", "reason: renew the approvals token\n", "secrets: GITHUB_TOKEN, AUTO_TOKEN\n"} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("status printed %q, want a line %q", stdout.String(), want)
				}
			}
		})
	}
}
