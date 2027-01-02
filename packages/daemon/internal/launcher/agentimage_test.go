package launcher

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/omprules"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// TestAStartNamesTheFileItsImageLacks covers a pod whose image has no activate-role or no adapter.
// The start must say which file is missing and where, and touch nothing of the agent's task.
func TestAStartNamesTheFileItsImageLacks(t *testing.T) {
	t.Parallel()
	m := &manager{cfg: Config{Sandbox: "legion-legion-legion-208", PodUID: "pod-1"}}
	dir := t.TempDir()
	there := filepath.Join(dir, "activate-role")
	if err := os.WriteFile(there, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(dir, "index.js")
	if err := os.WriteFile(adapter, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	claude := filepath.Join(dir, "claude")
	if err := os.WriteFile(claude, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	order := shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, SkillInstaller: there, Executable: claude}
	argv := []string{"/bin/sh", adapter}
	if err := m.agentFilesOfTheImage(order, argv); err != nil {
		t.Fatalf("a start whose files are all there: %v", err)
	}
	installed := order
	installed.Executable = filepath.Join(dir, "installed-by-the-start-script", "claude")
	if err := m.agentFilesOfTheImage(installed, argv); err != nil {
		t.Fatalf("a start whose own script installs Claude Code was refused: %v", err)
	}
	missing := filepath.Join(dir, "opt", "legion", "bin", "activate-role")
	lacking := order
	lacking.SkillInstaller = missing
	err := m.agentFilesOfTheImage(lacking, argv)
	if err == nil || !strings.Contains(err.Error(), missing) ||
		!strings.Contains(err.Error(), "image") || !strings.Contains(err.Error(), "legion-legion-legion-208") {
		t.Fatalf("a start whose image has no skill installer gave %v, want the path %s and the image of this pod named", err, missing)
	}
	without := order
	without.Beside = [][]string{{filepath.Join(dir, "envoy-agent")}}
	if err := m.agentFilesOfTheImage(without, argv); err == nil || !strings.Contains(err.Error(), without.Beside[0][0]) {
		t.Fatalf("a start whose image lacks the program beside the agent gave %v, want its path named: no message would reach the agent", err)
	}
	gone := filepath.Join(dir, "claude-code-acp", "dist", "index.js")
	if err := m.agentFilesOfTheImage(order, []string{"/bin/sh", gone}); err == nil || !strings.Contains(err.Error(), gone) {
		t.Fatalf("a start whose image has no adapter gave %v, want the path %s named", err, gone)
	}
	if err := m.agentFilesOfTheImage(order, []string{"node", "dist/index.js"}); err != nil {
		t.Fatalf("a command of relative names is for the role's own PATH to find: %v", err)
	}
	unwritten := filepath.Join(dir, "private", "g1", "omp-rules")
	if err := m.agentFilesOfTheImage(order, []string{"/bin/sh", "acp", "--extension", unwritten}); err != nil {
		t.Fatalf("a start whose rules are written only after this check was refused: %v", err)
	}
}

// TestAnAgentStartsWithoutThePluginsThatItsImageLacks covers an image without the plugins of Legion and Envoy. A file
// outside the image that is missing stays named, because a file of the start is written only later.
func TestAnAgentStartsWithoutThePluginsThatItsImageLacks(t *testing.T) {
	t.Parallel()
	image := t.TempDir() + "/"
	there, gone := image+"superpowers", image+"pi-envoy"
	if err := os.Mkdir(there, 0o755); err != nil {
		t.Fatal(err)
	}
	rules := "/var/run/legion/private/g1/omp-rules"
	command := shimwire.LauncherStart{
		Argv: []string{"omp", "acp", "--extension", gone, "--extension", there, "--extension", rules},
		Agent: &shimwire.LauncherAgentOrder{
			PluginDirs: []string{gone, there},
			ToolServers: []shimwire.LauncherToolServer{
				{Name: "legion", Command: "bun", Args: []string{gone + "/dist/envoy-channel.js"}},
				{Name: "other", Command: "bun", Args: []string{there}},
			},
		},
	}
	given := slices.Clone(command.Argv)
	started, missing := withoutMissingPlugins(command, image)
	if want := []string{"omp", "acp", "--extension", there, "--extension", rules}; !slices.Equal(started.Argv, want) {
		t.Errorf("the agent's command is %q, want %q", started.Argv, want)
	}
	if !slices.Equal(started.Agent.PluginDirs, []string{there}) {
		t.Errorf("the agent's plugin directories are %q, want only %s", started.Agent.PluginDirs, there)
	}
	if servers := started.Agent.ToolServers; len(servers) != 1 || servers[0].Name != "other" {
		t.Errorf("the agent's tool servers are %+v, want only the one whose file is there", servers)
	}
	if want := []string{gone, gone, gone + "/dist/envoy-channel.js"}; !slices.Equal(missing, want) {
		t.Errorf("the launcher says that %q is missing, want %q", missing, want)
	}
	if !slices.Equal(command.Argv, given) || len(command.Agent.PluginDirs) != 2 || len(command.Agent.ToolServers) != 2 {
		t.Errorf("the daemon's own order changed to %+v", command)
	}
}

// The command of an agent program names files that its start fills itself, which no image holds before the start:
// the rules of Oh My Pi among the generation's private files (`--extension <generation>/omp-rules`, which the actor's
// start and the pod's agentArgv give an Oh My Pi program where the launcher writes nested files), and a plugin of the
// generation's install (rolestart.PluginGenDir, where the start script installs the plugins that the spec names). Both
// follow `--extension`, whose word agentFilesOfTheImage does not read. A real launcher takes the start and writes the
// rules.
//
// Control (run first): an agentFilesOfTheImage that reads the rules, or the plugin, refuses the start, as neither is in
// the image, and the case fails.
func TestAnAgentStartWhoseCommandNamesFilesItsStartFillsIsTaken(t *testing.T) {
	t.Parallel()
	a := newAgentLive(t)
	const generation = 3
	start := a.order("tester", generation)
	rules := filepath.Join(generationDir(a.roleView, generation), omprules.Dir)
	plugin := RoleStateHome("tester") + "/legion-plugins/" + shimwire.GenerationDir(generation) + "/node_modules/@sjawhar/pi-envoy"
	start.Argv = append(start.Argv, "--extension", plugin, "--extension", rules)
	maps.Copy(start.Files, omprules.Files())
	if result := a.conn.start(start); !result.OK {
		t.Fatalf("the start of an agent run whose command names the rules %s and the plugin %s: %q; the launcher's log:\n%s",
			rules, plugin, result.Error, a.log.String())
	}
	if _, err := os.Stat(filepath.Join(generationDir(a.private, generation), omprules.Dir)); err != nil {
		t.Errorf("the launcher took the start and wrote no rules: %v", err)
	}
}
