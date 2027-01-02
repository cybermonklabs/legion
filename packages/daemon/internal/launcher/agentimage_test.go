package launcher

import (
	"maps"
	"os"
	"path/filepath"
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
	if err := m.agentFilesOfTheImage(order, argv, 7); err != nil {
		t.Fatalf("a start whose files are all there: %v", err)
	}
	installed := order
	installed.Executable = filepath.Join(dir, "installed-by-the-start-script", "claude")
	if err := m.agentFilesOfTheImage(installed, argv, 7); err != nil {
		t.Fatalf("a start whose own script installs Claude Code was refused: %v", err)
	}
	missing := filepath.Join(dir, "opt", "legion", "bin", "activate-role")
	lacking := order
	lacking.SkillInstaller = missing
	err := m.agentFilesOfTheImage(lacking, argv, 7)
	if err == nil || !strings.Contains(err.Error(), missing) ||
		!strings.Contains(err.Error(), "image") || !strings.Contains(err.Error(), "legion-legion-legion-208") {
		t.Fatalf("a start whose image has no skill installer gave %v, want the path %s and the image of this pod named", err, missing)
	}
	gone := filepath.Join(dir, "claude-code-acp", "dist", "index.js")
	if err := m.agentFilesOfTheImage(order, []string{"/bin/sh", gone}, 7); err == nil || !strings.Contains(err.Error(), gone) {
		t.Fatalf("a start whose image has no adapter gave %v, want the path %s named", err, gone)
	}
	if err := m.agentFilesOfTheImage(order, []string{"node", "dist/index.js"}, 7); err != nil {
		t.Fatalf("a command of relative names is for the role's own PATH to find: %v", err)
	}
}

// The command of an agent program names files that its start fills itself, which no image holds before the start:
// the rules of Oh My Pi among the generation's private files (`--extension <generation>/omp-rules`, which the actor's
// start and the pod's agentArgv give an Oh My Pi program where the launcher writes nested files), and a plugin of the
// generation's install (RolePluginGenDir, where the start script installs the plugins that the spec names). A real
// launcher takes the start and writes the rules.
//
// Control (run first): an agentFilesOfTheImage that reads every absolute word of the command refuses the start, as
// the rules' directory is not in the image, and the case fails.
func TestAnAgentStartWhoseCommandNamesFilesItsStartFillsIsTaken(t *testing.T) {
	t.Parallel()
	a := newAgentLive(t)
	const generation = 3
	start := a.order("tester", generation)
	rules := filepath.Join(generationDir(a.roleView, generation), omprules.Dir)
	plugin := RolePluginGenDir(RoleStateHome("tester"), generation) + "/node_modules/@sjawhar/pi-envoy"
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
