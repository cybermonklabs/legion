package tmux

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestTheOrderOfAPaneNamesTheRoleWhoseSkillsItsAgentGets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ role, servesAs, skillsOf claim.Role }{
		{"checker", claim.RoleReviewer, claim.RoleReviewer},
		{claim.RoleTester, "", claim.RoleTester},
	} {
		state := t.TempDir()
		prompt := filepath.Join(state, "role.md")
		if err := os.WriteFile(prompt, []byte("Check the work."), 0o600); err != nil {
			t.Fatal(err)
		}
		spec := testSpec()
		spec.Role, spec.ServesAs = tc.role, tc.servesAs
		spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
		launcher := claudeLauncher{launch: ClaudeLaunch{Binary: "/bin/true", PluginDir: state, Bun: "/bin/true", Adapter: []string{"/bin/true"}, SkillInstaller: "/bin/true"}}
		start, err := launcher.agentRun(spec, Host{StateDir: state}, prompt, state, "")
		if err != nil {
			t.Fatal(err)
		}
		if start.Agent.Role != string(tc.role) || start.Agent.RoleType != string(tc.skillsOf) {
			t.Errorf("the order of %s names the role %q with the skills of %q, want the skills of %s", tc.role, start.Agent.Role, start.Agent.RoleType, tc.skillsOf)
		}
	}
}
