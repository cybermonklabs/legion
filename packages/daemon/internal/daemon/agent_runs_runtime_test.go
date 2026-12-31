package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

type agentProgramRuntime struct {
	runtime.Runtime
}

func (agentProgramRuntime) AgentConnection(claim.Token, string, uint64) (uint64, bool) {
	return 1, true
}

func (agentProgramRuntime) AgentTurn(claim.Token, string, uint64) (string, bool) { return "", true }

func (agentProgramRuntime) AgentCancelTurn(context.Context, claim.Token, string, uint64, string) (bool, error) {
	return false, nil
}

func (agentProgramRuntime) AgentCompact(context.Context, claim.Token, string, uint64, string) (bool, string, error) {
	return false, "", nil
}

func (agentProgramRuntime) AgentEnrollment(context.Context, claim.Token, string, uint64, string) error {
	return nil
}

func (agentProgramRuntime) AgentPodToken(context.Context, claim.Token, string, uint64) (string, error) {
	return "", nil
}

func TestTheSettingOfAgentRolesRefusesARuntimeThatRunsNoAgentProgram(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		roles   []claim.Role
		runtime runtime.Runtime
		holds   bool
		refuses string
	}{
		{name: "no role of the new way keeps every runtime as it is", runtime: fake.NewRuntime()},
		{name: "a runtime that runs an agent program holds the runs", roles: []claim.Role{claim.RoleImplementer},
			runtime: agentProgramRuntime{Runtime: fake.NewRuntime()}, holds: true},
		{name: "a runtime that runs none refuses the start", roles: []claim.Role{claim.RoleImplementer},
			runtime: fake.NewRuntime(), refuses: "acp_roles", holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Config{ACPRoles: tc.roles}
			cfg.Runtime.Name = "tmux"
			p := plan{project: "legion"}
			if err := prepareAgentRuns(t.Context(), cfg, &p, taskCustodyTestStore(t), nil, quietLogger()); err != nil {
				t.Fatal(err)
			}
			err := checkAgentLauncher(cfg, tc.runtime)
			switch {
			case tc.refuses != "":
				if err == nil || !strings.Contains(err.Error(), tc.refuses) {
					t.Fatalf("checkAgentLauncher = %v, want a refusal that names %q", err, tc.refuses)
				}
			case err != nil:
				t.Fatalf("checkAgentLauncher = %v, want no refusal", err)
			case tc.holds != (p.agentRegistry != nil):
				t.Fatalf("prepared registry %v, want a registry %v", p.agentRegistry, tc.holds)
			}
		})
	}
}
