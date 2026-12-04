package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestAReviewerPaneKeepsTheIssueWorkspaceSeparateFromItsStartDirectory(t *testing.T) {
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("sjawhar/legion")
	shared := filepath.Join(stateDir, "workspaces", "sjawhar", "legion", "legion-43")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	spec.Role = claim.RoleReviewer
	dir, err := r.workspaceDir(spec)
	if err != nil || dir != shared {
		t.Fatalf("issue workspace = %q, %v; want %s", dir, err, shared)
	}
	start, err := r.startDir(spec, dir)
	if err != nil || start == shared || strings.HasPrefix(start, shared+string(os.PathSeparator)) {
		t.Fatalf("reviewer starts at %q, %v; want a directory outside %s", start, err, shared)
	}
	if info, err := os.Stat(start); err != nil || !info.IsDir() {
		t.Fatalf("reviewer launch directory %s was not created: %v", start, err)
	}
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	if _, err := r.workspaceDir(spec); err == nil || !strings.Contains(err.Error(), shared) {
		t.Fatalf("missing issue workspace: %v", err)
	}
}
