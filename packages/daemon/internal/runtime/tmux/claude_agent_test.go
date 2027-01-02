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
}
