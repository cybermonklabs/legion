package runtime

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestTheRefusalOfARoleClaudeCodeDoesNotRunNamesThePhaseWorkers(t *testing.T) {
	claude := Backends[BackendClaude]
	if got, want := claude.RunsWhat(), "planner, implementer, tester, reviewer, merger"; got != want {
		t.Errorf("Claude Code RunsWhat() = %q, want %q", got, want)
	}
	for role, want := range map[claim.Role]bool{
		claim.RoleImplementer: true, claim.RoleArchitect: false, claim.RoleController: false, "checker": false,
	} {
		if got := claude.Runs(role); got != want {
			t.Errorf("Claude Code Runs(%q) = %v, want %v", role, got, want)
		}
		if !Backends[BackendOmp].Runs(role) {
			t.Errorf("Oh My Pi Runs(%q) = false, want true", role)
		}
	}
}
