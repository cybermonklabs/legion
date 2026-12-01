package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestAReviewerPaneUsesTheExistingIssueWorkspace(t *testing.T) {
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("sjawhar/legion")
	shared := filepath.Join(stateDir, "workspaces", "sjawhar", "legion", "legion-43")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleImplementer, claim.RoleTester} {
		spec.Role = role
		if dir, err := r.workspaceDir(spec); err != nil || dir != shared {
			t.Errorf("the %s starts in %q, %v; want %s", role, dir, err, shared)
		}
	}
	spec.Role = claim.RoleReviewer
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	if _, err := r.workspaceDir(spec); err == nil || !strings.Contains(err.Error(), shared) {
		t.Fatalf("missing issue workspace: %v", err)
	}
}
