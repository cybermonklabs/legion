package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
