package main

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

func TestStatusSaysWhoseRequestItIs(t *testing.T) {
	quoted := strconv.Quote(sessionA)
	for _, c := range []struct {
		name, session, state, display, label string
		escaped                              bool
	}{
		{"this session's", sessionA, "pending", sessionA, "this session", false},
		{"a different process id, pending", sessionB, "pending", sessionA, "differs from this process's session id", false},
		{"a different process id, decided", sessionB, "granted", sessionA, "differs from this process's session id", false},
		{"a process that names no session", "", "pending", sessionA, "this process names no session id", false},
		{"a value that is not a session id names no session", "session-a", "pending", "session-a", "this process names no session id", false},
		{"an escaped id that decodes to this session", sessionA, "pending", quoted, "this session", true},
		{"a literal id stored as written", sessionA, "pending", quoted, "differs from this process's session id", false},
		{"malformed escaped id", sessionA, "pending", sessionA, "differs from this process's session id", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			forgedBroker(t, map[string]any{"GET /v1/requests/": map[string]any{
				"state": c.state, "session_id": c.display, "session_id_escaped": c.escaped, "reason": "renew the approvals token",
				"secrets": []any{map[string]any{"name": "GITHUB_TOKEN", "decision": "approval"}, map[string]any{"name": "AUTO_TOKEN", "decision": "automatic"}},
			}})
			useSession(t, map[string]string{"OMP_SESSION_ID": c.session}, agentsessiontest.Case{Processes: agentsessiontest.UnderOhMyPi}.Ancestry())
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
