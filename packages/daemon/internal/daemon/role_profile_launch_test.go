package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestRebuiltProfileReachesEveryControllerAndWorkerLaunch(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	composer, err := prompts.New(state)
	if err != nil {
		t.Fatal(err)
	}
	s := specs{stateDir: state, project: "acme", prompts: composer}
	for _, role := range append([]claim.Role{claim.RoleController}, claim.Roles...) {
		token := claim.ControllerToken("acme")
		if role != claim.RoleController {
			token, err = claim.NewToken("acme", "ACME-1", role)
			if err != nil {
				t.Fatal(err)
			}
		}
		launch, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Role: role, Issue: "ACME-1", Tree: "ACME-1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := launch.Env[runtime.RoleProfileVariable]; got != runtime.RebuiltRoleProfile {
			t.Fatalf("%s launch profile = %q, want rebuilt", role, got)
		}
	}
}
