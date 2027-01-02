package tmux

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestATmuxClaudeAgentOnItsSecondRoleKeepsItsDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	host := Host{StateDir: stateDir}
	spec := testSpec()
	spec.Claim, spec.Role = "legion-omp-legion-43-implementer", claim.RoleTester
	launcher := NewClaudeLauncher(testClaude)
	got, err := launcher.SessionsDir(spec, host, nil, "/state/workspaces/LEGION-43")
	if want := filepath.Join(ClaudeConfigDir(stateDir, spec.Claim), "projects"); err != nil || got != want {
		t.Fatalf("SessionsDir of %s on the role tester = %q, %v; want its own %s", spec.Claim, got, err, want)
	}
	const session = "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	spec.ResumeSessionFile = filepath.Join(got, "-state-workspaces-LEGION-43", session+".jsonl")
	start, err := launcher.(claudeLauncher).agentRun(spec, host, paneRun{promptFile: filepath.Join(stateDir, "prompt.md")})
	if err != nil {
		t.Fatalf("the order of the tester generation of %s resuming %s: %v", spec.Claim, spec.ResumeSessionFile, err)
	}
	if start.Agent.Conversation != session {
		t.Errorf("the order goes on with %q, want the recorded session %s", start.Agent.Conversation, session)
	}
}
