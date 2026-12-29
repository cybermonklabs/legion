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
	if err := agentFilesOfTheImage(order, argv); err != nil {
		t.Fatalf("a start whose files are all there: %v", err)
	}
	missing := filepath.Join(dir, "opt", "legion", "bin", "activate-role")
	lacking := order
	lacking.SkillInstaller = missing
	err := agentFilesOfTheImage(lacking, argv)
	if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "image") {
		t.Fatalf("a start whose image has no skill installer gave %v, want the path %s and the image named", err, missing)
	}
	gone := filepath.Join(dir, "claude-code-acp", "dist", "index.js")
	if err := agentFilesOfTheImage(order, []string{"/bin/sh", gone}); err == nil || !strings.Contains(err.Error(), gone) {
		t.Fatalf("a start whose image has no adapter gave %v, want the path %s named", err, gone)
	}
	if err := agentFilesOfTheImage(order, []string{"node", "dist/index.js"}); err != nil {
		t.Fatalf("a command of relative names is for the role's own PATH to find: %v", err)
	}
}
