package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// allowFileTransport puts a git first on the role's PATH that allows the file transport too, by
// which the volume's remote is reached: a copy's fetch runs under provisioning's runner, which
// allows git the https transport alone (GIT_ALLOW_PROTOCOL), the one a pod's origin is reached by.
func (v *issueVolume) allowFileTransport(t *testing.T) {
	t.Helper()
	roleBin := t.TempDir()
	allowFile := "#!/bin/sh\nGIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\" exec \"$WINIT_REAL_GIT\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(roleBin, "git"), []byte(allowFile), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = roleBin + string(filepath.ListSeparator) + v.env["PATH"]
}

// sessionWorkingCopy runs the built `legion working-copy args…` as the agent session named agent
// runs it, in the issue's workspace with the volume's environment and its own LEGION_AGENT, and
// answers its standard output, its standard error and its exit.
func (v *issueVolume) sessionWorkingCopy(t *testing.T, legion, agent string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), legion, append([]string{"working-copy"}, args...)...)
	cmd.Dir = v.env["LEGION_WORKSPACE"]
	cmd.Env = append(v.process().environ, "LEGION_AGENT="+agent)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	return out.String(), errs.String(), err
}

// sessionCopy is the working copy of the session named agent on the branch whose working copy name
// is name (<KEY> or <KEY>.<part>), beside the issue's workspace ws.
func sessionCopy(ws, name, agent string) string {
	return filepath.Join(filepath.Dir(ws), strings.ToLower(name)+".agent."+agent)
}

// A joined tester and reviewer on one task each run the task's `legion working-copy --branch
// legion/<KEY>.<part>`: each gets a working copy of its own, a worktree of the shared clone on the
// task's branch, so an edit in one is not in the other's until it is pushed.
func TestJoinedSessionsOnOneTaskEachWorkInACopyOfTheirOwn(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v := newIssueVolume(t).withRemote(t, "main")
	branch := "legion/" + workingCopyIssue + ".a"
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/"+branch, "task.txt", "the task\n")
	ws := v.issueCopy(t)
	v.allowFileTransport(t)

	dirs := map[string]string{}
	for _, agent := range []string{"tester", "reviewer"} {
		stdout, stderr, err := v.sessionWorkingCopy(t, legion, agent, "--branch", branch)
		if err != nil {
			t.Fatalf("the %s's legion working-copy = %v, stdout %q, stderr %q; want exit 0", agent, err, stdout, stderr)
		}
		dirs[agent] = strings.TrimSuffix(stdout, "\n")
	}
	if dirs["tester"] == dirs["reviewer"] {
		t.Fatalf("the tester and the reviewer of one task were both given the working copy %s, want one of its own each", dirs["tester"])
	}
	for agent, dir := range dirs {
		if want := sessionCopy(ws, workingCopyIssue+".a", agent); dir != want {
			t.Fatalf("the %s was given the working copy %s, want its own %s", agent, dir, want)
		}
		v.awaitCodegraphBuild(t, dir, 1)
		if common := v.git(t, "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir"); common != filepath.Join(v.clone(), ".git") {
			t.Fatalf("the %s's working copy %s keeps its objects in %s, want the shared clone's %s", agent, dir, common, filepath.Join(v.clone(), ".git"))
		}
		if body, err := os.ReadFile(filepath.Join(dir, "task.txt")); err != nil || string(body) != "the task\n" {
			t.Fatalf("the %s's working copy holds task.txt as %q, %v; want the task branch's file", agent, body, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dirs["tester"], "tested.txt"), []byte("the tester's edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.jj(t, "log", "-r", "@", "--no-graph", "-T", "commit_id", "-R", dirs["tester"])
	if _, err := os.Stat(filepath.Join(dirs["reviewer"], "tested.txt")); !os.IsNotExist(err) {
		t.Fatalf("the tester's unpushed edit reads in the reviewer's working copy (%v), want it in the tester's alone", err)
	}
}

// A previous step's background job goes on writing in its session's working copy of the issue's
// branch while a next change's task starts another session's copy at the head the merge moved the
// branch to: the start moves that session's own copy alone, and the job's copy keeps its commit and
// every line the job wrote.
func TestANextChangesStartLeavesAPreviousStepsWriterAlone(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	issueBranch := "legion/" + workingCopyIssue
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/"+issueBranch, "change.txt", "the change\n")
	head := v.remoteCommit(t, "refs/heads/"+issueBranch)
	ws := v.issueCopy(t)
	v.allowFileTransport(t)

	stdout, stderr, err := v.sessionWorkingCopy(t, legion, "implementer", "--branch", issueBranch)
	if err != nil {
		t.Fatalf("the implementer's legion working-copy = %v, stdout %q, stderr %q; want exit 0", err, stdout, stderr)
	}
	implementer := strings.TrimSuffix(stdout, "\n")
	// The tester's session worked the change before too, so its own copy stands on the head the
	// merge moves the branch from.
	if stdout, stderr, err := v.sessionWorkingCopy(t, legion, "tester", "--branch", issueBranch); err != nil {
		t.Fatalf("the tester's legion working-copy = %v, stdout %q, stderr %q; want exit 0", err, stdout, stderr)
	}
	job := filepath.Join(implementer, "job.log")
	stop, wrote := make(chan struct{}), make(chan int)
	go func() {
		for line := 0; ; line++ {
			select {
			case <-stop:
				wrote <- line
				return
			default:
			}
			file, err := os.OpenFile(job, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err == nil {
				_, err = fmt.Fprintf(file, "line %d\n", line)
				_ = file.Close()
			}
			if err != nil {
				wrote <- -1
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	squash := v.git(t, "--git-dir="+remote, "commit-tree", head+"^{tree}", "-p", "refs/heads/main", "-m", "the change (#1)")
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/main", squash)
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/"+issueBranch, squash)

	stdout, stderr, err = v.sessionWorkingCopy(t, legion, "tester", "--branch", issueBranch, "--base", "main", "--merged-head", head)
	close(stop)
	lines := <-wrote
	if err != nil {
		t.Fatalf("the next change's start beside the implementer's background job = %v, stdout %q, stderr %q; want exit 0, the job's working copy left to it", err, stdout, stderr)
	}
	tester := sessionCopy(ws, workingCopyIssue, "tester")
	if want := sessionCopy(ws, workingCopyIssue, "implementer"); implementer != want {
		t.Fatalf("the implementer was given the working copy %s, want its own %s", implementer, want)
	}
	if !strings.Contains(stdout, "The working copy "+tester+" moved from commit ") {
		t.Fatalf("the next change's start printed %q, want the move of the tester's own working copy %s", stdout, tester)
	}
	if parent := v.commitAt(t, tester, "@-"); parent != squash {
		t.Fatalf("the tester's working copy stands on %s after the start, want the merged branch's head %s", parent, squash)
	}
	if parent := v.commitAt(t, implementer, "@-"); parent != head {
		t.Fatalf("the implementer's working copy stands on %s after another session's start, want it left on %s", parent, head)
	}
	body, err := os.ReadFile(job)
	if lines < 1 || err != nil || strings.Count(string(body), "\n") != lines {
		t.Fatalf("the background job wrote %d lines and its file reads %q, %v; want every line it wrote", lines, body, err)
	}
	for _, dir := range []string{implementer, tester} {
		v.awaitCodegraphBuild(t, dir, 1)
	}
}
