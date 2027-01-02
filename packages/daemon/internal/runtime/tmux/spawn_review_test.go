package tmux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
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

func TestAPlansReviewPanesUseTheIssueWorkspace(t *testing.T) {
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
