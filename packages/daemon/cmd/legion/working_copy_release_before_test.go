package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// releaseBeforeWorkingCopy runs the built `legion working-copy args…` as a role a daemon of the
// release before launched into a pod of this release runs it: in the issue's workspace, with the
// volume's environment and no LEGION_AGENT, which that daemon tells no role. It answers the
// command's standard output, its standard error and its exit.
func (v *issueVolume) releaseBeforeWorkingCopy(t *testing.T, legion string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	environ := []string{}
	for _, entry := range v.process().environ {
		if !strings.HasPrefix(entry, workspace.AgentEnv+"=") {
			environ = append(environ, entry)
		}
	}
	cmd := exec.CommandContext(testwait.Context(t), legion, append([]string{"working-copy"}, args...)...)
	cmd.Dir = v.env["LEGION_WORKSPACE"]
	cmd.Env = environ
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	return out.String(), errs.String(), err
}

// A daemon of the release before, after a rollback, launches roles into the issue pods this
// release made, which keep this release's image: it tells them no LEGION_AGENT, and its roles work
// the copies every session of the issue shared. Its task of a task's branch names `legion
// working-copy --branch legion/<KEY>.<part>`, which makes the shared copy <key>.<part> beside the
// issue's workspace and prints it, as that release's command did. Its task of the issue's own
// branch names no command, and its roles work in the issue's workspace, which this release
// provisioned with no file: `legion working-copy --branch legion/<KEY>`, which the role's shim runs
// the same way at its launch, checks that workspace out whole and prints it. Each holds its
// branch's tree.
func TestWorkingCopyOfARoleOfTheReleaseBeforeReachesATreeWithFiles(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	issueBranch, taskBranch := "legion/"+workingCopyIssue, "legion/"+workingCopyIssue+".a"
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/"+issueBranch, "issue.txt", "the issue\n")
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/"+taskBranch, "task.txt", "the task\n")
	ws := v.issueCopy(t)
	v.allowFileTransport(t)
	if _, err := os.Stat(filepath.Join(ws, "issue.txt")); err == nil {
		t.Fatalf("fixture: the issue's workspace %s holds issue.txt as this release provisioned it, want no file", ws)
	}

	stdout, stderr, err := v.releaseBeforeWorkingCopy(t, legion, "--branch", issueBranch)
	if err != nil || stdout != ws+"\n" {
		t.Fatalf("legion working-copy --branch %s with no LEGION_AGENT = %v, stdout %q, stderr %q; want exit 0 and the issue's workspace %s", issueBranch, err, stdout, stderr, ws)
	}
	v.awaitCodegraphBuild(t, ws, 1)
	if body, err := os.ReadFile(filepath.Join(ws, "issue.txt")); err != nil || string(body) != "the issue\n" {
		t.Fatalf("the issue's workspace holds issue.txt as %q, %v; want the issue branch's file", body, err)
	}

	shared := filepath.Join(filepath.Dir(ws), strings.ToLower(workingCopyIssue)+".a")
	stdout, stderr, err = v.releaseBeforeWorkingCopy(t, legion, "--branch", taskBranch)
	if err != nil || stdout != shared+"\n" {
		t.Fatalf("legion working-copy --branch %s with no LEGION_AGENT = %v, stdout %q, stderr %q; want exit 0 and the shared copy %s", taskBranch, err, stdout, stderr, shared)
	}
	v.awaitCodegraphBuild(t, shared, 1)
	if body, err := os.ReadFile(filepath.Join(shared, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the shared copy holds task.txt as %q, %v; want the task branch's file", body, err)
	}
}

// A next change's task of the release before names `legion working-copy --branch legion/<KEY>
// --base <base> --merged-head <head>` with no LEGION_AGENT: it starts the issue's workspace, the
// copy that release's roles work in, on the branch's head after the merge, as that release's
// command did, checking it out whole first where this release provisioned it with no file.
func TestWorkingCopyOfARoleOfTheReleaseBeforeStartsTheIssuesWorkspace(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	issueBranch := "legion/" + workingCopyIssue
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/"+issueBranch, "change.txt", "the change\n")
	head := v.remoteCommit(t, "refs/heads/"+issueBranch)
	ws := v.issueCopy(t)
	v.allowFileTransport(t)
	squash := v.git(t, "--git-dir="+remote, "commit-tree", head+"^{tree}", "-p", "refs/heads/main", "-m", "the change (#1)")
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/main", squash)
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/"+issueBranch, squash)
	from := v.commitAt(t, ws, "@")

	stdout, stderr, err := v.releaseBeforeWorkingCopy(t, legion, "--branch", issueBranch, "--base", "main", "--merged-head", head)
	want := fmt.Sprintf("The working copy %s moved from commit %s to %s, the head of %s after the merge.\n", ws, from, squash, issueBranch)
	if err != nil || stdout != want {
		t.Fatalf("legion working-copy --base with no LEGION_AGENT = %v, stdout %q, stderr %q; want exit 0 and %q", err, stdout, stderr, want)
	}
	v.awaitCodegraphBuild(t, ws, 1)
	if parent := v.commitAt(t, ws, "@-"); parent != squash {
		t.Fatalf("the issue's workspace stands on %s after the start, want the merged branch's head %s", parent, squash)
	}
	if body, err := os.ReadFile(filepath.Join(ws, "change.txt")); err != nil || string(body) != "the change\n" {
		t.Fatalf("the issue's workspace holds change.txt as %q, %v; want the merged tree's file", body, err)
	}
}
