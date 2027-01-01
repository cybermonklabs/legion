package tmux

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestAPanesOrderSaysHowOftenItsRoleTriesAgainAfterAModelError(t *testing.T) {
	t.Parallel()
	for role, want := range map[claim.Role]int{claim.RoleImplementer: 6, claim.RoleArchitect: math.MaxInt32} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			token, err := claim.NewToken("legion", "LEGION-1", role)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			start, err := claudeLauncher{}.agentRun(runtime.SpawnSpec{Claim: token, Issue: "LEGION-1", Role: role, Generation: 1,
				AgentProgram: shimwire.AgentProgramClaudeCode}, Host{StateDir: dir}, filepath.Join(dir, "role.md"), dir, "")
			if err != nil {
				t.Fatal(err)
			}
			if start.Agent.NewTries != want {
				t.Errorf("the order allows %d new tries after a model error, want %d", start.Agent.NewTries, want)
			}
		})
	}
}
