package tmux

import (
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Recovery replays a hand-over only into a Claude Code no listed setting reaches, on the condition
// that no Legion launch sets one. So each Claude Code pane this runtime opens, for each role Claude
// Code runs, gives the bridge an environment and a command line in which the bridge's own check
// (claudebridge.Config.UncoveredSetting) finds none: the pane environment beneath the pane's -e
// pairs, those pairs, the PATH the pane's command exports, and Claude Code's command line after
// claude-bridge's "--", word for word as the pane's shell reads it. That command line passes no
// --managed-settings either, read here apart from the bridge's check.
func TestNoClaudeCodePaneSetsASettingTheBridgesCoverageCheckLists(t *testing.T) {
	t.Parallel()
	for _, role := range runtime.Backends[runtime.BackendClaude].Roles {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
				o.Launchers = map[runtime.Backend]Launcher{runtime.BackendOmp: NewOmpLauncher(nil, "omp"), runtime.BackendClaude: NewClaudeLauncher(testClaude)}
			})
			spec := f.spec(t, role)
			spec.Backend = runtime.BackendClaude
			_, pairs := newWindow(t, f, spec)
			env := make([]string, 0, len(f.paneEnv)+len(pairs)+1)
			for _, name := range slices.Sorted(maps.Keys(f.paneEnv)) {
				env = append(env, name+"="+f.paneEnv[name])
			}
			env = append(append(env, pairs...), "PATH="+f.paneLaunchPath())
			claude := claudeCommandOf(t, f.paneCommand(t))
			if managed := slices.IndexFunc(claude, func(arg string) bool { return strings.HasPrefix(arg, "--managed-settings") }); managed >= 0 {
				t.Errorf("the %s's Claude Code pane passes %s, which loads managed settings the bridge does not read", role, claude[managed])
			}
			cfg, err := claudebridge.Configure(claude, env)
			if err != nil {
				t.Fatal(err)
			}
			if why := cfg.UncoveredSetting(); why != "" {
				t.Errorf("the %s's Claude Code pane carries a listed setting, so no restart replays into it: %s", role, why)
			}
		})
	}
}

// claudeCommandOf is Claude Code's command line in command, a pane's command: the words of the
// command the shim runs that follow claude-bridge's "--", as the pane's shell reads them.
func claudeCommandOf(t *testing.T, command string) []string {
	t.Helper()
	_, shim, ok := strings.Cut(command, " worker-shim ")
	if ok {
		_, shim, ok = strings.Cut(shim, " -- ")
	}
	if !ok {
		t.Fatalf("the pane's command %q runs no command under the shim", command)
	}
	out, err := exec.Command("/bin/sh", "-c", `printf '%s\0' `+shim).Output()
	if err != nil {
		t.Fatalf("the shell cannot read the shim's command %q: %v", shim, err)
	}
	words := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	at := slices.Index(words, "claude-bridge")
	if at < 0 || at+2 >= len(words) || words[at+1] != "--" {
		t.Fatalf("the shim's command %q runs no claude-bridge -- claude", words)
	}
	return words[at+2:]
}
