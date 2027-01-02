package runtime

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestEachBackendRunsTheRolesOfLegion(t *testing.T) {
	claude := Backends[BackendClaude]
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect, claim.RoleController, "checker"} {
		if got, want := claude.RunsOrdered(role), claim.IsLegionRole(role); got != want {
			t.Errorf("Claude Code RunsOrdered(%q) = %v, want %v", role, got, want)
		}
		if got, want := Backends[BackendCodex].RunsOrdered(role), claim.IsLegionRole(role); got != want {
			t.Errorf("Codex RunsOrdered(%q) = %v, want %v", role, got, want)
		}
		if !Backends[BackendOmp].RunsOrdered(role) {
			t.Errorf("Oh My Pi RunsOrdered(%q) = false, want true", role)
		}
	}
}
