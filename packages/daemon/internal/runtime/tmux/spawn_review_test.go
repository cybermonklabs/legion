package tmux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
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
	review, err := workspace.ReviewLocation(stateDir, spec.Repository, spec.Issue)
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

// A reviewer's spec carries its git shim's directory (PathDirs, internal/daemon's reviewerGit). The
// pane's PATH is the launcher directory first, then that directory, then the operator's own
// `runtime.tmux.pane_env` PATH with the launcher directory removed, so the shim answers for `git`
// while the wrappers the launcher directory holds answer first for every tool and the operator's
// own directories still reach the pane.
func TestAReviewerPanesPathCarriesPaneEnvsBehindTheLauncherDirectory(t *testing.T) {
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	shim := filepath.Join(workspace.ReviewGitDir(stateDir), "bin")
	operator := strings.Join([]string{launcher, "/opt/toolchain/bin", "/usr/bin"}, string(filepath.ListSeparator))
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir, o.PaneEnv = stateDir, map[string]string{"PATH": operator}
	})
	spec := f.spec(t, claim.RoleReviewer)
	spec.PathDirs = []string{shim}

	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn a reviewer: %v", err)
	}

	want := strings.Join([]string{launcher, shim, "/opt/toolchain/bin", "/usr/bin"}, string(filepath.ListSeparator))
	command := f.paneCommand(t)
	for _, part := range []string{"export PATH=" + want + " && ", " --path " + want + " "} {
		if !strings.Contains(command, part) {
			t.Errorf("the reviewer pane's command = %q, want %q in it", command, part)
		}
	}
	if err := CheckLauncherFirst(want, stateDir); err != nil {
		t.Errorf("the reviewer pane's PATH %s: %v", want, err)
	}
}

// When the process's PATH differs from the pane's own PATH (an environment override or a test rig),
// the reviewer's launch still puts only the launcher directory and the reviewer's git shim in front
// of the pane's own PATH; none of the process's own PATH directories land in front of the pane's.
func TestAReviewerPanesPathAddsOnlyItsShimWhenProcessAndPanePathsDiffer(t *testing.T) {
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	reviewGit, err := workspace.InstallReviewGit(workspace.ReviewGitDir(stateDir), paneuser.Modes{})
	if err != nil {
		t.Fatalf("InstallReviewGit: %v", err)
	}
	t.Setenv("PATH", strings.Join([]string{"/process/only/bin", "/usr/bin"}, string(filepath.ListSeparator)))
	panePath := strings.Join([]string{launcher, "/pane/only/bin", "/bin"}, string(filepath.ListSeparator))
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir, o.Environ = stateDir, []string{"PATH=" + panePath}
	})
	spec := f.spec(t, claim.RoleReviewer)
	pathDirs, extra := reviewGit.Env(nil)
	spec.PathDirs = pathDirs
	for name, value := range extra {
		spec.Env[name] = value
	}

	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn a reviewer: %v", err)
	}

	want := strings.Join([]string{launcher, reviewGit.Bin, "/pane/only/bin", "/bin"}, string(filepath.ListSeparator))
	command := f.paneCommand(t)
	for _, part := range []string{"export PATH=" + want + " && ", " --path " + want + " "} {
		if !strings.Contains(command, part) {
			t.Errorf("the reviewer pane's command = %q, want %q in it", command, part)
		}
	}
}
