//go:build linux

package launcher

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestRoleStartsInTheTaskCopyAndReusesIt(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	fixture := fixturegit.Isolated(t, t.TempDir())
	clone, ws := layIssueDisk(t, fixture, root)
	t.Setenv("LEGION_WORKSPACE", ws)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	localGit := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(localGit, []byte("#!/bin/sh\nGIT_ALLOW_PROTOCOL=file exec \"$LEGION_TEST_REAL_GIT\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunnerIn(procgroup.NoReaper, append(fixture.Env, "LEGION_TEST_REAL_GIT="+git), workspace.CommandTimeout,
		map[string]string{"git": localGit, "jj": fixturegit.CompiledJJ(t)})
	at := fixture.Run(clone, "git", "rev-parse", "refs/remotes/origin/main")
	const branch = "legion/LEGION-208.test"
	taskDir := ws + ".test"
	issueFile := filepath.Join(ws, "base.txt")
	if err := os.WriteFile(issueFile, []byte("the issue is still working\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if err := startInRoleWorkspace(ctx, run, ws, "", workspace.Checkout{TaskBranch: branch, Commit: at}); err != nil {
		t.Fatal(err)
	}
	pwd, err := exec.Command("/bin/pwd").Output()
	if err != nil || strings.TrimSpace(string(pwd)) != taskDir {
		t.Fatalf("role child ran in %q, %v; want %s", strings.TrimSpace(string(pwd)), err, taskDir)
	}
	if body, err := os.ReadFile(filepath.Join(taskDir, "base.txt")); err != nil || string(body) != "base\n" {
		t.Errorf("task copy's base.txt = %q, %v; want the requested revision, not the issue's files", body, err)
	}
	if body, err := os.ReadFile(issueFile); err != nil || string(body) != "the issue is still working\n" {
		t.Errorf("issue copy's base.txt = %q, %v; want its uncommitted work unchanged", body, err)
	}
	if got := os.Getenv("LEGION_WORKSPACE"); got != ws {
		t.Errorf("LEGION_WORKSPACE = %q, want the issue copy %s", got, ws)
	}
	work := filepath.Join(taskDir, "work.txt")
	if err := os.WriteFile(work, []byte("task work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("f", 40)
	if err := startInRoleWorkspace(ctx, run, ws, "", workspace.Checkout{TaskBranch: branch, Commit: missing}); err != nil {
		t.Errorf("the next launch could not reuse its existing copy: %v", err)
	}
	if body, err := os.ReadFile(work); err != nil || string(body) != "task work\n" {
		t.Errorf("the next launch found %q, %v in the task's work, want it unchanged", body, err)
	}
	const missingBranch = "legion/LEGION-208.missing"
	if err := startInRoleWorkspace(ctx, run, ws, "", workspace.Checkout{TaskBranch: missingBranch, Commit: missing}); err == nil {
		t.Error("role setup succeeded for a missing revision in a new copy")
	}
	missingDir := ws + ".missing"
	if _, err := os.Lstat(missingDir); !os.IsNotExist(err) {
		t.Errorf("role setup left a copy for the missing revision: %v", err)
	}
	target := workspace.Checkout{TaskBranch: branch, Commit: missing, RequestID: "r44-relaunch", Base: at}
	if err := startInRoleWorkspace(ctx, run, ws, "", target); err != nil {
		t.Fatalf("confirmed launch could not open its existing copy: %v", err)
	}
	if body, err := os.ReadFile(work); err != nil || string(body) != "task work\n" {
		t.Fatalf("confirmed launch found %q, %v in the task's work, want it unchanged", body, err)
	}
	if err := os.WriteFile(missingDir, []byte("occupied task path"), 0o600); err != nil {
		t.Fatal(err)
	}
	occupied := workspace.Checkout{TaskBranch: missingBranch, Commit: at, RequestID: "r44-occupied", Base: at}
	if err := startInRoleWorkspace(ctx, run, ws, "", occupied); !errors.Is(err, workspace.ErrWorkspaceUnopenable) || !strings.Contains(err.Error(), missingDir) {
		t.Errorf("confirmed launch with an occupied task path returned %v, want an open failure naming %s", err, missingDir)
	}
	if body, err := os.ReadFile(missingDir); err != nil || string(body) != "occupied task path" {
		t.Fatalf("confirmed launch changed the occupied path: %q, %v", body, err)
	}
	if err := os.Remove(filepath.Join(taskDir, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := startInRoleWorkspace(ctx, run, ws, "", target); !errors.Is(err, workspace.ErrWorkspaceUnopenable) || !strings.Contains(err.Error(), taskDir) {
		t.Fatalf("confirmed launch opening the damaged copy returned %v, want an open failure naming %s", err, taskDir)
	}
	if err := workspace.RecordCreated(ws, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := startInRoleWorkspace(ctx, run, ws, "", workspace.Checkout{Commit: missing, RequestID: "r44-shared", Base: at}); err != nil {
		t.Fatalf("confirmed shared launch could not attach without fetching the missing revision: %v", err)
	}
	if body, err := os.ReadFile(issueFile); err != nil || string(body) != "the issue is still working\n" {
		t.Fatalf("confirmed shared launch left the issue's draft = %q, %v", body, err)
	}
}

func TestR44RoleReportsUnopenableWorkspaceBeforeReviewSetup(t *testing.T) {
	root := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	_, ws := layIssueDisk(t, fixture, root)
	if err := os.Rename(filepath.Join(ws, ".jj"), filepath.Join(ws, "held-jj")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_WORKSPACE", ws)
	t.Setenv(workspace.TaskRepositoryVariable, "")
	t.Setenv(workspace.TaskCheckoutRequestEnv, "confirmed-review")
	t.Setenv(workspace.TaskCopyBranchEnv, "")
	t.Setenv(workspace.ReviewHeadEnv, "also-invalid-to-check-precedence")
	err := roleWorkspaceWithReviewCover(testwait.Context(t), func(string) error { return nil })
	if !errors.Is(err, workspace.ErrWorkspaceUnopenable) || !strings.Contains(err.Error(), ws) {
		t.Fatalf("workspace and review setup were both invalid, got %v; want workspace-open failure for %s", err, ws)
	}
}
