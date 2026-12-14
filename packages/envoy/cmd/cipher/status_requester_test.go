package main

import (
	"bytes"
	"strings"
	"testing"
)

// TestStatusSaysWhoseRequestItIs: status prints the session that made the request, saying whether
// that is the session this process names, and, while the request is pending, that only that
// session can cancel it; for a process that names no session it says so, since the broker then
// compares the session its enrollment records, which this process does not know. It prints the
// request's reason and names too. A broker from before those fields sends none of them, and status
// prints none of their lines (main_test.go's status rows pin its whole output).
func TestStatusSaysWhoseRequestItIs(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (forgedBroker and the
	// session variables below, t.Setenv).
	for _, c := range []struct{ name, session, state, want string }{
		{"this session's", "session-a", "pending", "session: session-a (this session)\n"},
		{"another session's, pending", "session-b", "pending", "session: session-a (another session; only it can cancel this request)\n"},
		{"another session's, decided", "session-b", "granted", "session: session-a (another session)\n"},
		{"a process that names no session", "", "pending", "session: session-a (this process names no session id; the broker compares the one its enrollment records)\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			forgedBroker(t, map[string]any{"GET /v1/requests/": map[string]any{
				"state": c.state, "session_id": "session-a", "reason": "renew the approvals token",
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
			for _, want := range []string{c.want, "reason: renew the approvals token\n", "secrets: GITHUB_TOKEN, AUTO_TOKEN\n"} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("status printed %q, want a line %q", stdout.String(), want)
				}
			}
		})
	}
}
