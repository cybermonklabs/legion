package tmux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

func TestAReviewerPaneUsesTheIssueWorkspace(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// A reviewer's pane is given the PATH every pane is given (launchPath): the launcher directory
// first, then the operator's own `runtime.tmux.pane_env` PATH with the launcher directory removed,
// so the wrappers the launcher directory holds answer first for every tool and the operator's own
// directories still reach the pane. Nothing of the reviewer's own rides that PATH.
func TestAReviewerPanesPathIsPaneEnvsBehindTheLauncherDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	operator := strings.Join([]string{launcher, "/opt/toolchain/bin", "/usr/bin"}, string(filepath.ListSeparator))
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir, o.PaneEnv = stateDir, map[string]string{"PATH": operator}
	})
	spec := f.spec(t, claim.RoleReviewer)

	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn a reviewer: %v", err)
	}

	want := operator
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
// the reviewer's launch still puts only the launcher directory in front of the pane's own PATH;
// none of the process's own PATH directories land in the pane's.
//
// Not parallel: it sets the process's PATH (t.Setenv).
func TestAReviewerPanesPathTakesNothingOfTheProcessPath(t *testing.T) {
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	t.Setenv("PATH", strings.Join([]string{"/process/only/bin", "/usr/bin"}, string(filepath.ListSeparator)))
	panePath := strings.Join([]string{launcher, "/pane/only/bin", "/bin"}, string(filepath.ListSeparator))
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir, o.Environ = stateDir, []string{"PATH=" + panePath}
	})
	spec := f.spec(t, claim.RoleReviewer)

	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn a reviewer: %v", err)
	}

	want := panePath
	command := f.paneCommand(t)
	for _, part := range []string{"export PATH=" + want + " && ", " --path " + want + " "} {
		if !strings.Contains(command, part) {
			t.Errorf("the reviewer pane's command = %q, want %q in it", command, part)
		}
	}
	if strings.Contains(command, "/process/only/bin") {
		t.Errorf("the reviewer pane's command = %q, which names a directory of the process's own PATH", command)
	}
}
