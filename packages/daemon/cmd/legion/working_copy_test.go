package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workingCopyIssue = "DEMO-1"

func (v *issueVolume) issueCopy(t *testing.T) string {
	t.Helper()
	v.provisionEnv()
	v.provisioned(t, workingCopyIssue)
	delete(v.env, provisionTokenFileEnv)
	v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "remote", "set-url", "origin", v.env["WINIT_REMOTE"])
	v.allowFileTransport(t)
	ws := v.workspace(workingCopyIssue)
	v.env["LEGION_WORKSPACE"] = ws
	return ws
}

func (v *issueVolume) allowFileTransport(t *testing.T) {
	t.Helper()
	roleBin := t.TempDir()
	allowFile := "#!/bin/sh\nGIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\" exec \"$WINIT_REAL_GIT\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(roleBin, "git"), []byte(allowFile), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = roleBin + string(filepath.ListSeparator) + v.env["PATH"]
}

func (v *issueVolume) remoteCommit(t *testing.T, ref string) string {
	t.Helper()
	return v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "rev-parse", ref)
}

func (v *issueVolume) commitAt(t *testing.T, dir, rev string) string {
	t.Helper()
	return v.jj(t, "log", "-r", rev, "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", dir)
}

func (v *issueVolume) lastOperation(t *testing.T, dir string) string {
	t.Helper()
	return v.jj(t, "op", "log", "--no-graph", "--limit", "1", "-T", "id", "--ignore-working-copy", "-R", dir)
}

func (v *issueVolume) workingCopy(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = runIn(context.Background(), append([]string{"legion", "working-copy"}, args...), &out, &errs, v.process())
	return code, out.String(), errs.String()
}

func taskVolume(t *testing.T) (v *issueVolume, ws, branch, task, head string) {
	t.Helper()
	v = newIssueVolume(t).withRemote(t, "main")
	branch = "legion/" + workingCopyIssue + ".a"
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/"+branch, "task.txt", "the task\n")
	head = v.remoteCommit(t, "refs/heads/"+branch)
	ws = v.issueCopy(t)
	task = filepath.Join(filepath.Dir(ws), strings.ToLower(workingCopyIssue)+".a")
	return v, ws, branch, task, head
}

func TestWorkingCopyMakesATaskCopyAndAgainChangesNothing(t *testing.T) {
	t.Parallel()
	v, ws, branch, task, head := taskVolume(t)

	run := func(round int) {
		t.Helper()
		code, stdout, stderr := v.workingCopy("--branch", branch)
		if code != 0 || stdout != task+"\n" {
			t.Fatalf("legion working-copy run %d = exit %d, stdout %q, stderr %q; want exit 0 and the task's working copy %s alone", round, code, stdout, stderr, task)
		}
	}

	run(1)
	if parent := v.commitAt(t, task, "@-"); parent != head {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, head)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v; want the branch's file", body, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "task.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the issue's workspace holds task.txt (%v), want the task's file in the task's working copy alone", err)
	}
	operation, at := v.lastOperation(t, task), v.commitAt(t, task, "@")

	run(2)
	if again, atAgain := v.lastOperation(t, task), v.commitAt(t, task, "@"); again != operation || atAgain != at {
		t.Fatalf("the second run moved the repository from operation %s to %s and the working copy from %s to %s, want neither moved", operation, again, at, atAgain)
	}
	if calls := v.codegraphCalls(t); calls != nil {
		t.Fatalf("outside an issue pod the command ran codegraph %q, want none", calls)
	}
}

func TestEveryRoleOfATaskReusesItsOneWorkingCopy(t *testing.T) {
	t.Parallel()
	v, _, branch, task, _ := taskVolume(t)
	const edit, written = "implemented.txt", "the implementer's edit\n"

	for _, role := range []string{"implementer", "tester", "reviewer"} {
		code, stdout, stderr := v.workingCopy("--branch", branch)
		if code != 0 || stdout != task+"\n" || stderr != "" {
			t.Fatalf("the %s's legion working-copy = exit %d, stdout %q, stderr %q; want exit 0 and the task's one working copy %s", role, code, stdout, stderr, task)
		}
		if role == "implementer" {
			if err := os.WriteFile(filepath.Join(task, edit), []byte(written), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if body, err := os.ReadFile(filepath.Join(task, edit)); err != nil || string(body) != written {
			t.Fatalf("after the %s's run the implementer's edit reads %q, %v; want it as the implementer left it", role, body, err)
		}
	}
	if common, want := v.git(t, "-C", task, "rev-parse", "--path-format=absolute", "--git-common-dir"), filepath.Join(v.clone(), ".git"); common != want {
		t.Fatalf("the task's working copy %s keeps its objects in %s, want the shared clone's %s", task, common, want)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v; want the task branch's file", body, err)
	}
}

func TestWorkingCopyChecksOutATaskCopyWhoseCheckoutDidNotRun(t *testing.T) {
	t.Parallel()
	v, _, branch, task, head := taskVolume(t)
	clone := v.clone()
	v.jj(t, "git", "fetch", "--branch", branch, "--ignore-working-copy", "-R", clone)
	v.jj(t, "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", clone)
	v.jj(t, "workspace", "add", task, "--name", filepath.Base(task), "--revision", head, "--sparse-patterns", "empty", "-R", clone)
	if _, err := os.Stat(filepath.Join(task, "task.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the registered working copy %s holds task.txt before any run (%v), want no file: the test's own premise", task, err)
	}
	if marked, err := workspace.HasCheckoutMarker(task); err != nil || marked {
		t.Fatalf("the registered working copy %s carries a checkout marker (%t, %v), want none: the test's own premise", task, marked, err)
	}
	registered := v.commitAt(t, task, "@")

	run := func(round int) {
		t.Helper()
		code, stdout, stderr := v.workingCopy("--branch", branch)
		if code != 0 || stdout != task+"\n" {
			t.Fatalf("legion working-copy run %d = exit %d, stdout %q, stderr %q; want exit 0 and the task's working copy %s alone", round, code, stdout, stderr, task)
		}
	}

	run(1)
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v after the run; want the branch's file, its checkout finished", body, err)
	}
	if parent := v.commitAt(t, task, "@-"); parent != head {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, head)
	}
	if at := v.commitAt(t, task, "@"); at != registered {
		t.Fatalf("the task's working copy is commit %s after the run, want %s, the one it was registered with: a copy with no marker is checked out where it stands, not added again", at, registered)
	}
	operation := v.lastOperation(t, task)

	run(2)
	if again, at := v.lastOperation(t, task), v.commitAt(t, task, "@"); again != operation || at != registered {
		t.Fatalf("the second run moved the repository from operation %s to %s and the working copy from %s to %s, want neither moved", operation, again, registered, at)
	}
}

func TestWorkingCopyFinishesAMarkedTaskCheckoutWithoutDiscardingWork(t *testing.T) {
	t.Parallel()
	v, _, branch, task, head := taskVolume(t)
	clone := v.clone()
	v.jj(t, "git", "fetch", "--branch", branch, "--ignore-working-copy", "-R", clone)
	v.jj(t, "bookmark", "track", branch+"@origin", "--ignore-working-copy", "-R", clone)
	v.jj(t, "workspace", "add", task, "--name", filepath.Base(task), "--revision", head, "--sparse-patterns", "empty", "-R", clone)
	published := filepath.Join(task, "task.txt")
	if _, err := os.Stat(published); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the partial checkout already has task.txt: stat error %v", err)
	}
	before, err := os.Stat(task)
	if err != nil {
		t.Fatal(err)
	}
	aside := task + ".removing"
	if err := os.Mkdir(aside, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(task, ".jj", "legion-checkout")
	edits := []struct{ path, body string }{
		{filepath.Join(task, "notes.txt"), "unpushed task notes\n"},
		{filepath.Join(aside, "saved.txt"), "work from an earlier checkout\n"},
	}
	for _, edit := range edits {
		if err := os.WriteFile(edit.path, []byte(edit.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := v.workingCopy("--branch", branch)
	if code != 0 || stdout != task+"\n" {
		t.Fatalf("legion working-copy = exit %d, stdout %q, stderr %q; want exit 0 and %s", code, stdout, stderr, task)
	}
	after, err := os.Stat(task)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("legion working-copy replaced %s: stat error %v", task, err)
	}
	for _, file := range append(edits, struct{ path, body string }{published, "the task\n"}) {
		if got, err := os.ReadFile(file.path); err != nil || string(got) != file.body {
			t.Errorf("%s holds %q, %v; want %q", file.path, got, err, file.body)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the finished checkout still has its marker: stat error %v", err)
	}
}

func TestWorkingCopyInAPodStartsTheTaskCopysCodegraphBuild(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v, ws, branch, task, _ := taskVolume(t)

	cmd := exec.CommandContext(testwait.Context(t), legion, "working-copy", "--branch", branch)
	cmd.Dir = ws
	cmd.Env = append(v.process().environ, "LEGION_WARM_CODEGRAPH=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stdout.String() != task+"\n" {
		t.Fatalf("legion working-copy in a pod = %v, stdout %q, stderr %q; want exit 0 and the task's working copy %s", err, stdout.String(), stderr.String(), task)
	}
	v.awaitCodegraphBuild(t, task, 1)
	if calls := v.codegraphCalls(t); !slices.Contains(calls, "init") {
		t.Fatalf("the CodeGraph build ran codegraph %q, want its init of the new working copy", calls)
	}
}

func (v *issueVolume) awaitCodegraphBuild(t *testing.T, dir string, round int) {
	t.Helper()
	log := filepath.Join(v.tmp, "codegraph-warm-"+filepath.Base(dir)+".log")
	lease := filepath.Join(dir, ".codegraph", "legion-warm.lock")
	testwait.Eventually(t, fmt.Sprintf("the CodeGraph build %d of %s to end (%s)", round, dir, log), func() bool {
		body, _ := os.ReadFile(log)
		_, err := os.Stat(lease)
		return strings.Count(string(body), dir+" built the index") >= round && errors.Is(err, os.ErrNotExist)
	})
}

func TestWorkingCopyOfTheIssuesOwnBranchIsTheIssuesWorkspace(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	ws := v.issueCopy(t)
	operation := v.lastOperation(t, ws)

	code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue)
	if code != 0 || stdout != ws+"\n" || stderr != "" {
		t.Fatalf("legion working-copy --branch legion/%s = exit %d, stdout %q, stderr %q; want exit 0 and the issue's workspace %s", workingCopyIssue, code, stdout, stderr, ws)
	}
	if again := v.lastOperation(t, ws); again != operation {
		t.Fatalf("the command moved the repository from operation %s to %s, want it left as it was", operation, again)
	}
}

func mergedIssue(t *testing.T) (v *issueVolume, ws, head string) {
	t.Helper()
	v = newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/legion/"+workingCopyIssue, "change.txt", "the change\n")
	head = v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)
	ws = v.issueCopy(t)
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the provisioned workspace stands on %s, want the branch's head %s", parent, head)
	}
	squash := v.git(t, "--git-dir="+remote, "commit-tree", head+"^{tree}", "-p", "refs/heads/main", "-m", "the change (#1)")
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/main", squash)
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/legion/"+workingCopyIssue, squash)
	return v, ws, head
}

func TestWorkingCopyStartsTheIssuesWorkspaceAtItsBranchAfterAMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ahead bool
	}{
		{name: "the base level with the branch"},
		{name: "the base ahead of the branch", ahead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ws, head := mergedIssue(t)
			from := v.commitAt(t, ws, "@")
			merged := v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)
			moved := fmt.Sprintf("The working copy %s moved from commit %s to %s, the head of legion/%s after the merge.\n", ws, from, merged, workingCopyIssue)
			behind := fmt.Sprintf("Branch main on origin holds commits that legion/%s does not hold.\n", workingCopyIssue)
			if tc.ahead {
				v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/main", "later.txt", "merged after the change\n")
			}

			code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue, "--base", "main", "--merged-head", head)
			if code != 0 || stdout != ws+"\n" || !strings.Contains(stderr, moved) || strings.Contains(stderr, behind) != tc.ahead {
				t.Fatalf("legion working-copy = exit %d, stdout %q, stderr %q; want exit 0, the workspace %s, %q on stderr, and %q there only where the base is ahead (%t)",
					code, stdout, stderr, ws, moved, behind, tc.ahead)
			}
			if parent := v.commitAt(t, ws, "@-"); parent != merged {
				t.Fatalf("the workspace stands on %s after the start, want the merged branch's head %s", parent, merged)
			}
		})
	}
}

func TestWorkingCopyRefusesToLeaveWorkBehind(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	left := filepath.Join(ws, "left.txt")
	if err := os.WriteFile(left, []byte("work no bookmark holds\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue, "--base", "main", "--merged-head", head)
	work := v.commitAt(t, ws, "@")
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "legion working-copy: ") ||
		!strings.Contains(stderr, work) || !strings.Contains(stderr, "bookmark create") {
		t.Fatalf("legion working-copy over work left behind = exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the work %s and the jj command that saves it", code, stdout, stderr, work)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the refused start moved the working copy onto %s, want it left on %s", parent, head)
	}
	if body, err := os.ReadFile(left); err != nil || string(body) != "work no bookmark holds\n" {
		t.Fatalf("the work left behind reads %q, %v after the refusal, want it as it was written", body, err)
	}
}

func TestWorkingCopyStartsOnceTheRefusalsBookmarkSavesTheWork(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	const written, name = "work no bookmark holds\n", "saved_work"
	if err := os.WriteFile(filepath.Join(ws, "left.txt"), []byte(written), 0o644); err != nil {
		t.Fatal(err)
	}
	start := []string{"--branch", "legion/" + workingCopyIssue, "--base", "main", "--merged-head", head}
	merged := v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)

	code, stdout, stderr := v.workingCopy(start...)
	work := v.commitAt(t, ws, "@")
	if code != 1 || stdout != "" || !strings.Contains(stderr, work) {
		t.Fatalf("legion working-copy over work left behind = exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the work %s", code, stdout, stderr, work)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the refused start moved the working copy onto %s, want it left on %s", parent, head)
	}
	if body, err := os.ReadFile(filepath.Join(ws, "left.txt")); err != nil || string(body) != written {
		t.Fatalf("the work left behind reads %q, %v after the refusal, want it as it was written", body, err)
	}
	_, rest, found := strings.Cut(stderr, "`jj bookmark create ")
	remedy, _, closed := strings.Cut(rest, "`")
	if !found || !closed || !strings.Contains(remedy, "'<name>'") {
		t.Fatalf("the refusal %q names no `jj bookmark create '<name>' …` to save the work", stderr)
	}
	save := fixturegit.Runner{TB: t, Env: v.process().environ}
	if out, err := save.Try(ws, "sh", "-c", "jj bookmark create "+strings.Replace(remedy, "'<name>'", name, 1)); err != nil {
		t.Fatalf("the refusal's command `jj bookmark create %s` with the name %s = %v (%s), want the work saved", remedy, name, err, out)
	}

	holds := func(round string) {
		t.Helper()
		if parent := v.commitAt(t, ws, "@-"); parent != merged {
			t.Fatalf("after the %s start the workspace stands on %s, want the branch's head after the merge, %s", round, parent, merged)
		}
		if saved := v.commitAt(t, ws, name); saved != work {
			t.Fatalf("after the %s start bookmark %s stands on %s, want the work %s", round, name, saved, work)
		}
		if body := v.runner(t).Out(v.root, v.realJJ, "file", "show", "-r", name, `root:"left.txt"`, "--ignore-working-copy", "-R", ws); body != written {
			t.Fatalf("after the %s start left.txt at bookmark %s reads %q, want %q as it was written", round, name, body, written)
		}
		if parent := v.commitAt(t, ws, name+"-"); parent != head {
			t.Fatalf("after the %s start the saved work's parent is %s, want %s, the head the workspace stood on", round, parent, head)
		}
	}
	for _, round := range []string{"second", "third"} {
		if code, stdout, stderr := v.workingCopy(start...); code != 0 || stdout != ws+"\n" {
			t.Fatalf("the %s legion working-copy, with the work saved = exit %d, stdout %q, stderr %q; want exit 0 and the workspace %s", round, code, stdout, stderr, ws)
		}
		holds(round)
	}
}

func TestWorkingCopyRefusesWhatItCannotActOn(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name        string
		args        []string
		noWorkspace bool
		code        int
		says        string
	}{
		{name: "no --branch", args: []string{"--base", "main", "--merged-head", head}, code: 2, says: "--branch"},
		{name: "--base without --merged-head", args: []string{"--branch", "legion/" + workingCopyIssue, "--base", "main"}, code: 2, says: "--merged-head"},
		{name: "--base with a task's branch", args: []string{"--branch", "legion/" + workingCopyIssue + ".a", "--base", "main", "--merged-head", head}, code: 1, says: "a task's branch"},
		{name: "a branch of another issue", args: []string{"--branch", "legion/OTHER-2.a"}, code: 1, says: "legion/OTHER-2.a"},
		{name: "no LEGION_WORKSPACE", args: []string{"--branch", "legion/" + workingCopyIssue + ".a"}, noWorkspace: true, code: 1, says: "LEGION_WORKSPACE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t)
			if !tc.noWorkspace {
				v.env["LEGION_WORKSPACE"] = v.workspace(workingCopyIssue)
			}
			code, stdout, stderr := v.workingCopy(tc.args...)
			if code != tc.code || stdout != "" || !strings.HasPrefix(stderr, "legion working-copy: ") || !strings.Contains(stderr, tc.says) {
				t.Fatalf("legion working-copy %q = exit %d, stdout %q, stderr %q; want exit %d and a refusal naming %q", tc.args, code, stdout, stderr, tc.code, tc.says)
			}
			if calls := v.jjCalls(t); calls != nil {
				t.Fatalf("the refused call ran jj %q, want none", calls)
			}
		})
	}
}
