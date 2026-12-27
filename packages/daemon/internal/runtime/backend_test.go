package runtime

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The refusal of a role Claude Code does not run lists what it runs: the five phase workers. It
// runs no other role, neither the architect nor the controller nor a role of an issue's plan,
// while Oh My Pi runs every role.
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
