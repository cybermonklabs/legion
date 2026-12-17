package sandbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Recovery replays a hand-over only into a Claude Code no listed setting reaches, on the condition
// that no Legion launch sets one. So each Claude Code launch this runtime builds, for each role
// Claude Code runs and for a resumed session, gives the bridge an environment and a command line in
// which the bridge's own check (claudebridge.Config.UncoveredSetting) finds none: the role
// container's environment with the start command's after it, as the launcher passes both on
// (workerOf), and Claude Code's command line after claude-bridge's "--", as the plugin selector
// execs it.
func TestNoClaudeCodePodLaunchSetsASettingTheBridgesCoverageCheckLists(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	specs := map[string]runtime.SpawnSpec{"tester, resumed": claudeResumeSpec(t)}
	for _, role := range runtime.Backends[runtime.BackendClaude].Roles {
		token, err := claim.NewToken("legion", testTree, role)
		if err != nil {
			t.Fatal(err)
		}
		spec := testSpec(t, token, role, testTree)
		spec.Backend = runtime.BackendClaude
		specs[string(role)] = spec
	}
	for name, spec := range specs {
		t.Run(name, func(t *testing.T) {
			argv := newClaudeLayoutRecorder(t, false).agentArgv(t, launchOf(t, r, spec), r.agent)
			at := slices.Index(argv, "--")
			if at < 1 || argv[at-1] != "claude-bridge" {
				t.Fatalf("the launch runs %q, not claude-bridge -- claude", argv)
			}
			var env []string
			for _, v := range workerOf(t, r, spec).Env {
				env = append(env, v.Name+"="+v.Value)
			}
			cfg, err := claudebridge.Configure(argv[at+1:], env)
			if err != nil {
				t.Fatal(err)
			}
			if why := cfg.UncoveredSetting(); why != "" {
				t.Errorf("the %s's Claude Code launch carries a listed setting, so no restart replays into it: %s", name, why)
			}
		})
	}
}
