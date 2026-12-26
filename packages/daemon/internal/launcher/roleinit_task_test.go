//go:build linux

package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestRoleStartsInTheTaskCopyAndReusesIt(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	f := newReadFixture(t, root, t.TempDir())
	t.Setenv("LEGION_WORKSPACE", f.ws)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	localGit := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(localGit, []byte("#!/bin/sh\nGIT_ALLOW_PROTOCOL=file exec \"$LEGION_TEST_REAL_GIT\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunnerIn(procgroup.NoReaper, append(f.run.Env, "LEGION_TEST_REAL_GIT="+git), workspace.CommandTimeout,
		map[string]string{"git": localGit, "jj": fixturegit.CompiledJJ(t)})
	at := f.run.Run(f.clone, "git", "rev-parse", "refs/remotes/origin/main")
	const branch = "legion/LEGION-208.test"
	taskDir := f.ws + ".test"
	issueFile := filepath.Join(f.ws, "base.txt")
	if err := os.WriteFile(issueFile, []byte("the issue is still working\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if err := startInRoleWorkspace(ctx, run, f.ws, branch, at); err != nil {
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
	if got := os.Getenv("LEGION_WORKSPACE"); got != f.ws {
		t.Errorf("LEGION_WORKSPACE = %q, want the issue copy %s", got, f.ws)
	}
	work := filepath.Join(taskDir, "work.txt")
	if err := os.WriteFile(work, []byte("task work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("f", 40)
	if err := startInRoleWorkspace(ctx, run, f.ws, branch, missing); err != nil {
		t.Errorf("the next launch could not reuse its existing copy: %v", err)
	}
	if body, err := os.ReadFile(work); err != nil || string(body) != "task work\n" {
		t.Errorf("the next launch found %q, %v in the task's work, want it unchanged", body, err)
	}
	if err := startInRoleWorkspace(ctx, run, f.ws, "legion/LEGION-208.missing", missing); err == nil {
		t.Error("role setup succeeded for a missing revision in a new copy")
	}
	if _, err := os.Stat(f.ws + ".missing"); !os.IsNotExist(err) {
		t.Errorf("role setup left a copy for the missing revision: %v", err)
	}
}
