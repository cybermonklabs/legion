package daemon

import (
	"context"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestRoleProfileReachesControllerAndWorkerLaunches(t *testing.T) {
	t.Parallel()
	for _, profile := range []config.RoleProfile{"", config.RoleProfileLegacy, config.RoleProfileRebuilt} {
		t.Run(strconv.Quote(string(profile)), func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			composer, err := prompts.New(state, profile)
			if err != nil {
				t.Fatal(err)
			}
			s := specs{stateDir: state, project: "acme", prompts: composer, roleProfile: profile}
			for _, role := range []claim.Role{claim.RoleController, claim.RoleArchitect, claim.RoleTester} {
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
				if got := launch.Env[config.RoleProfileVariable]; got != profile.Word() {
					t.Fatalf("%s launch profile = %q, want %q", role, got, profile.Word())
				}
			}
		})
	}
}
