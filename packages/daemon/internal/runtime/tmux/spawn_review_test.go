package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestAReviewerPaneUsesTheIssueWorkspace(t *testing.T) {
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
	if err := os.Remove(shared); err != nil {
		t.Fatal(err)
	}
	if _, err := r.workspaceDir(spec); err == nil || !strings.Contains(err.Error(), shared) {
		t.Fatalf("missing issue workspace: %v", err)
	}
}

// A pane of each review role the deployment defines starts in the issue workspace, as the
// reviewer's pane and every other role's do: no role has a directory of its own.
func TestDeploymentReviewPanesUseTheIssueWorkspace(t *testing.T) {
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("acme/widgets")
	shared, err := WorkspaceDir(stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic", claim.RoleTester, claim.RoleImplementer} {
		spec.Role = role
		if dir, err := r.workspaceDir(spec); err != nil || dir != shared {
			t.Errorf("the %s's workspaceDir = %q, %v; want the issue's workspace %s", role, dir, err, shared)
		}
	}
}
