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
	t.Run("checkout", func(t *testing.T) { testRoleStartsInTheTaskCopy(t, false) })
	t.Run("virtual pod using its issue checkout", func(t *testing.T) { testRoleStartsInTheTaskCopy(t, true) })
}

func testRoleStartsInTheTaskCopy(t *testing.T, virtual bool) {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	fixture := fixturegit.Isolated(t, t.TempDir())
	clone, checkout := layIssueDisk(t, fixture, root)
	issueDir := checkout
	if virtual {
		useVirtualPaths(t, filepath.Join(root, "vws", "workspaces"), filepath.Join(root, "state"))
		issueDir = linkFallback(t, checkout, checkout)
	}
	t.Setenv("LEGION_WORKSPACE", issueDir)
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
	taskDir := issueDir + ".test"
	issueFile := filepath.Join(checkout, "base.txt")
	if err := os.WriteFile(issueFile, []byte("the issue is still working\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if err := startInRoleWorkspace(ctx, run, issueDir, branch, at); err != nil {
		t.Fatal(err)
	}
	child, err := exec.Command("/bin/sh", "-c", `pwd -P; printf '%s\n' "$LEGION_WORKSPACE"`).Output()
	if lines := strings.Split(strings.TrimSpace(string(child)), "\n"); err != nil || len(lines) != 2 || lines[0] != checkout+".test" || lines[1] != issueDir {
		t.Fatalf("role child reported %q, %v; want cwd %s and LEGION_WORKSPACE %s", child, err, checkout+".test", issueDir)
	}
	if body, err := os.ReadFile(filepath.Join(taskDir, "base.txt")); err != nil || string(body) != "base\n" {
		t.Errorf("task copy's base.txt = %q, %v; want the requested revision, not the issue's files", body, err)
	}
	if body, err := os.ReadFile(issueFile); err != nil || string(body) != "the issue is still working\n" {
		t.Errorf("issue copy's base.txt = %q, %v; want its uncommitted work unchanged", body, err)
	}
	if got := fixture.Run(taskDir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"); got != at {
		t.Errorf("jj in the plugin's task directory found %q, want the task at %s", got, at)
	}
	work := filepath.Join(taskDir, "work.txt")
	if err := os.WriteFile(work, []byte("task work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(checkout+".test", "work.txt")); err != nil || string(body) != "task work\n" {
		t.Errorf("the issue disk has %q, %v written through the task path, want the task's work", body, err)
	}
	missing := strings.Repeat("f", 40)
	if err := startInRoleWorkspace(ctx, run, issueDir, branch, missing); err != nil {
		t.Errorf("the next launch could not reuse its existing copy: %v", err)
	}
	if body, err := os.ReadFile(work); err != nil || string(body) != "task work\n" {
		t.Errorf("the next launch found %q, %v in the task's work, want it unchanged", body, err)
	}
	if err := startInRoleWorkspace(ctx, run, issueDir, "legion/LEGION-208.missing", missing); err == nil {
		t.Error("role setup succeeded for a missing revision in a new copy")
	}
	if _, err := os.Lstat(issueDir + ".missing"); !os.IsNotExist(err) {
		t.Errorf("role setup left a path for the missing revision: %v", err)
	}
}
