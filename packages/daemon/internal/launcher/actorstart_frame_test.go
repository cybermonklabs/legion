package launcher_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/actors/actorstart"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

// The start that package actorstart builds for an issue's implementer that runs its agent program
// passes the actor launcher's check of its XDG_STATE_HOME, the role's state home, where the launcher
// lists the saved reports; the same start naming another state home is refused by that check.
func TestTheActorStartOfAnIssueRolePassesTheLaunchersStateHomeCheck(t *testing.T) {
	t.Parallel()
	rolePrompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(rolePrompt, []byte("You are the implementer.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	frame, err := actorstart.Frame(actorstart.Input{
		Spec: runtime.SpawnSpec{
			Claim: "legion-legion-legion-208-implementer", Project: "legion", Role: "implementer", Generation: 1,
			BootToken: "boot-g1", Tree: "LEGION-208", Issue: "LEGION-208", Backend: runtime.BackendClaude,
			AgentProgram: shimwire.AgentProgramClaudeCode, Repository: ghrepo.MustParse("sjawhar/legion-smoke"),
			DefaultBranch: "main", Prompt: runtime.PromptParts{RolePromptPaths: []string{rolePrompt}},
		},
		Project: "legion", ActorUID: "actor-uid", SessionDSNFile: "/var/run/legion/session-store/dsn",
		StopGrace: 45 * time.Second, Connect: "wss://legion.legion.example:443/stream", StreamCAFile: "/etc/legion/stream/ca.pem",
		Session: "5f0c5a34-2b56-4d0e-9a53-6a1f0c1f7a10", Legion: "/opt/legion/bin/legion", GH: "/usr/local/bin/gh",
		Workspace: "/legion/workspaces/sjawhar/legion-smoke/legion-208", BootTimeout: 120 * time.Second,
		RegistrationIntervals: 3,
	})
	if err != nil {
		t.Fatalf("actorstart.Frame = %v", err)
	}
	if frame.Agent == nil {
		t.Fatal("the implementer's start has no agent order")
	}
	if own := filepath.Join(launcher.FixedRoot, launcher.RolePrivateDir, shimwire.GenerationDir(1)); filepath.Dir(frame.Agent.RoleTextFile) != own {
		t.Errorf("the start's text of the role is %s, want it among the role's own files of the generation, %s", frame.Agent.RoleTextFile, own)
	}
	err = launcher.ActorAgentSettings(t, "implementer", frame)
	if err == nil || strings.Contains(err.Error(), "XDG_STATE_HOME") || !strings.Contains(err.Error(), "the text of the role") {
		t.Errorf("the actor launcher's agent settings = %v; want the state home taken and the rig's own fixed root to refuse the text of the role", err)
	}
	other := frame
	other.Env = append(shimwire.WithoutEnv(frame.Env, "XDG_STATE_HOME"), "XDG_STATE_HOME=/legion/scratch/state/tester")
	if err := launcher.ActorAgentSettings(t, "implementer", other); err == nil ||
		!strings.Contains(err.Error(), "XDG_STATE_HOME is /legion/scratch/state/tester") {
		t.Errorf("the agent settings of a start naming another role's state home = %v, want the state home check to refuse it", err)
	}
}
