package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A reviewer's pane works in the reviewer's own clone of the issue (workspace.ReviewLocation),
// which the daemon made before the launch, and never in the issue's workspace, which the
// implementer and the tester write; a launch whose review clone is missing is refused rather
// than started in the shared one. Every other role's pane works in the issue's workspace.
func TestAReviewerPaneWorksInItsOwnClone(t *testing.T) {
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("sjawhar/legion")
	shared := filepath.Join(stateDir, "workspaces", "sjawhar", "legion", "legion-43")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	review, err := workspace.ReviewLocation(stateDir, spec.Repository, spec.Issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}

	spec.Role = claim.RoleReviewer
	if dir, err := r.workspaceDir(spec); err == nil || !strings.Contains(err.Error(), review) || !strings.Contains(err.Error(), "never provisioned") {
		t.Fatalf("a reviewer's workspaceDir before its clone was made = %q, %v; want a refusal naming %s", dir, err, review)
	}
	if err := os.MkdirAll(review, 0o700); err != nil {
		t.Fatal(err)
	}
	if dir, err := r.workspaceDir(spec); err != nil || dir != review {
		t.Fatalf("a reviewer's workspaceDir = %q, %v; want its own clone %s", dir, err, review)
	}

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		spec.Role = role
		if dir, err := r.workspaceDir(spec); err != nil || dir != shared {
			t.Errorf("the %s's workspaceDir = %q, %v; want the issue's workspace %s", role, dir, err, shared)
		}
	}
}

func TestDeploymentReviewPanesUseDistinctClones(t *testing.T) {
	stateDir := t.TempDir()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["security-reviewer"] = plan.RoleDef{Name: "security-reviewer", Type: plan.TypeReview}
	deployment.Roles["critic"] = plan.RoleDef{Name: "critic", Type: plan.TypeReview}
	r := &Runtime{stateDir: stateDir, reviewClone: deployment.ReviewsInOwnClone}
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("acme/widgets")
	shared, err := WorkspaceDir(stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	writerTask, err := workspace.TaskDir(shared, claim.TaskBranch(spec.Issue, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(writerTask, 0o700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(stateDir, "legion-pwd")
	if err := execfile.Write(shim, []byte("#!/bin/sh\npwd\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{shared: true}
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		spec.Role = role
		dir, err := workspace.ReviewLocation(stateDir, spec.Repository, spec.Issue, role)
		if err != nil {
			t.Fatal(err)
		}
		if seen[dir] {
			t.Fatalf("%s shares clone %s", role, dir)
		}
		seen[dir] = true
		if _, err := r.workspaceDir(spec); err == nil || !strings.Contains(err.Error(), "never provisioned") {
			t.Fatalf("the missing %s clone was not refused: %v", role, err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if got, err := r.workspaceDir(spec); err != nil || got != dir {
			t.Fatalf("%s's directory = %s, %v, want %s", role, got, err, dir)
		}
		actual, err := r.workspaceDir(spec)
		if err != nil {
			t.Fatal(err)
		}
		command := "tmux() { :; }; " + shimShellCommand("socket", "", actual, shim, "unix:///stream", "/token", "", "omp")
		output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", command).CombinedOutput()
		if cwd := strings.TrimSpace(string(output)); err != nil || cwd != dir || cwd == writerTask {
			t.Fatalf("%s's actual shim cwd = %s, %v, want private %s, not the tester's task checkout %s", role, cwd, err, dir, writerTask)
		}
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleArchitect} {
		spec.Role = role
		if got, err := r.workspaceDir(spec); err != nil || got != shared {
			t.Fatalf("%s's directory = %s, %v, want shared %s", role, got, err, shared)
		}
	}
}
