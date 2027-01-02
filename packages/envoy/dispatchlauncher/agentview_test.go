package dispatchlauncher

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/launcherwire"
)

func TestAgentView(t *testing.T) {
	saved := t.TempDir()
	launcher := startListen(t, func(line string) string {
		var request launcherwire.AgentRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			return ""
		}
		return startJSON(t, launcherwire.AgentIdentity{ID: request.ID, Role: "controller", Session: "launcher-session", Saved: saved}) + "\n"
	})
	identity, err := AgentView(t.Context(), launcher.Socket, "")
	launcher.startAssertAgent(t, 1)
	if err != nil || identity.ID == "" || identity.Issue != "" || identity.Role != "controller" || identity.Session != "launcher-session" || identity.Saved != saved {
		t.Fatalf("agent view = %#v, %v, want the launcher’s controller identity", identity, err)
	}
}

func TestAgentViewConflict(t *testing.T) {
	launcher := startAgent(t, t.TempDir(), "socket-session")
	identity, err := AgentView(t.Context(), launcher.Socket, "found-session")
	launcher.startAssertAgent(t, 1)
	problem := startError(t, err, "LAUNCHER_IDENTITY_CONFLICT", 1)
	if identity != (launcherwire.AgentIdentity{}) || !strings.Contains(problem.Detail, "socket-session") || !strings.Contains(problem.Detail, "found-session") {
		t.Fatalf("identity = %#v, error = %#v, want refusal naming both sessions", identity, err)
	}
}
