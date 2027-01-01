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
	"time"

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

func TestManagedWorkingCopyGitDiffTakesTwoFullCommitIDs(t *testing.T) {
	t.Parallel()
	v, issue, branch, _, head := taskVolume(t)
	if code, _, stderr := v.workingCopy("--branch", branch); code != 0 {
		t.Fatalf("provision the separate copy: exit %d: %s", code, stderr)
	}
	base := v.remoteCommit(t, "refs/heads/main")
	gitDir := filepath.Join(v.clone(), ".git")
	view := t.TempDir()
	if err := writeCodexWorkingCopyGit(view, gitDir, v.env["WINIT_REAL_GIT"], os.Args[0], "https://github.com/acme/widgets", workspace.GitOrigin{}); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) ([]byte, error) {
		argv := append([]string{"--git-dir=" + gitDir, "--work-tree=" + issue}, args...)
		cmd := exec.CommandContext(t.Context(), filepath.Join(view, "git"), argv...)
		cmd.Dir = issue
		return cmd.CombinedOutput()
	}
	diff := func(first, second string) ([]byte, error) {
		return invoke("diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--binary", first, second, "--")
	}
	if body, err := diff(base, head); err != nil || !bytes.Contains(body, []byte("+the task\n")) {
		t.Fatalf("diff of the two exact commits = %q, %v", body, err)
	}
	destination := filepath.Join(t.TempDir(), "unexpected")
	for _, args := range [][2]string{{"--output=" + destination, head}, {base, "--output=" + destination}, {base[:12], head}} {
		if body, err := diff(args[0], args[1]); err == nil {
			t.Errorf("diff accepted %q as full commit IDs: %s", args, body)
		}
	}
	paths := []string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", base, head, "--"}
	if body, err := invoke(append(slices.Clone(paths), "task.txt")...); err != nil || string(body) != "task.txt\x00" {
		t.Errorf("the managed name-only diff = %q (%v), want the task path and a NUL", body, err)
	}
	if body, err := invoke(append(slices.Clone(paths), ":(glob)*.txt")...); err != nil || len(body) != 0 {
		t.Errorf("the managed diff treated a literal path as a glob: %q (%v)", body, err)
	}
	for _, path := range []string{"../task.txt", "/task.txt", ".git/HEAD", ".jj/repo", "path/../task.txt"} {
		body, err := invoke(append(slices.Clone(paths), path)...)
		var refused *exec.ExitError
		if !errors.As(err, &refused) || refused.ExitCode() != 2 {
			t.Errorf("the managed wrapper did not refuse %q: %q (%v)", path, body, err)
		}
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the unsupported diff argument created %s, stat: %v", destination, err)
	}
}

func TestManagedWorkingCopyReopensWithItsUnpublishedWork(t *testing.T) {
	t.Parallel()
	v, issue, branch, task, _ := taskVolume(t)
	if code, _, stderr := v.workingCopy("--branch", branch); code != 0 {
		t.Fatalf("provision the separate copy: exit %d: %s", code, stderr)
	}
	v.jj(t, "commit", "-m", "unpublished task parent", "-R", task)
	parent := v.commitAt(t, task, "@-")
	writer := filepath.Join(t.TempDir(), "writer")
	v.jj(t, "workspace", "add", "--name", "parent-writer", "-r", parent, writer, "-R", task)
	v.jj(t, "edit", parent, "-R", writer)
	if err := os.WriteFile(filepath.Join(writer, "task.txt"), []byte("conflicting parent file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.jj(t, "describe", "-m", "rewritten task parent", "-R", writer)
	const edit = "unpublished task edit\n"
	if err := os.WriteFile(filepath.Join(task, "task.txt"), []byte(edit), 0o644); err != nil {
		t.Fatal(err)
	}
	if v.commitAt(t, task, "@-") == parent {
		t.Fatal("the sibling did not rewrite the task parent")
	}
	view := t.TempDir()
	if err := writeCodexWorkingCopyGit(view, filepath.Join(v.clone(), ".git"), v.env["WINIT_REAL_GIT"], os.Args[0], "https://github.com/acme/widgets", workspace.GitOrigin{}); err != nil {
		t.Fatal(err)
	}
	run := v.process().runner(15*time.Second, map[string]string{"git": filepath.Join(view, "git"), "jj": v.realJJ})
	reopened, err := workspace.ProvisionTask(t.Context(), t.Context(), run, issue, branch, func(line string) { t.Log(line) })
	if err != nil || reopened.Dir != task {
		t.Fatalf("reopen through the managed Git wrapper = %s, %v, want %s", reopened.Dir, err, task)
	}
	if got := v.commitAt(t, task, "@-"); got != parent {
		t.Errorf("the managed working copy moved from %s to %s", parent, got)
	}
	if got, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(got) != edit {
		t.Errorf("the retained task.txt on disk = %q (%v), want %q", got, err, edit)
	}
}

func TestManagedWorkingCopyReplaysCompatibleUnpublishedEdit(t *testing.T) {
	t.Parallel()
	v, _, branch, task, head := taskVolume(t)
	if code, _, stderr := v.workingCopy("--branch", branch); code != 0 {
		t.Fatalf("provision the separate copy: exit %d: %s", code, stderr)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(task, path), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const (
		nonce     = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		original  = "the task\n"
		edit      = "unpublished task edit\n"
		inherited = "file from the compatible update\n"
		later     = "file committed after the update\n"
	)
	v.jj(t, "status", "-R", task)
	before, oldOp := v.commitAt(t, task, "@"), v.lastOperation(t, task)
	write("task.txt", edit)
	v.jj(t, "--config=legion.recovery="+workspace.TOMLString(nonce), "status", "-R", task)
	saved := v.commitAt(t, task, "@")
	if saved == before {
		t.Fatal("the fixture did not snapshot the unpublished edit")
	}
	v.jj(t, "new", head, "-R", task)
	write("inherited.txt", inherited)
	v.jj(t, "commit", "-m", "compatible update", "-R", task)
	updated, updateOp := v.commitAt(t, task, "@"), v.lastOperation(t, task)
	write("later.txt", later)
	v.jj(t, "commit", "-m", "unrelated work after the update", "-R", task)
	current := v.commitAt(t, task, "@")
	if updated == before || current == updated || current == saved {
		t.Fatalf("the fixture needs distinct revisions for the update and later work: before %s, saved %s, updated %s, current %s", before, saved, updated, current)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != original {
		t.Fatalf("before replay, task.txt on disk = %q (%v), want %q", body, err, original)
	}
	write(".jj/legion-stale-pending", strings.Join([]string{oldOp, before, nonce, updateOp, updated}, "\n")+"\n")
	write(".jj/legion-stale-updated-"+nonce, updated+"\n")

	origin := fixturegit.NewHTTPOrigin(t, v.env["WINIT_REMOTE"], winitRepo, provisionToken)
	view := t.TempDir()
	ca := filepath.Join(view, "origin-ca.pem")
	if err := os.WriteFile(ca, origin.CA, 0o600); err != nil {
		t.Fatal(err)
	}
	askpass := filepath.Join(view, "askpass")
	if err := execfile.Write(askpass, []byte("#!/bin/sh\ncase \"$1\" in Username*) echo x-access-token ;; Password*) echo "+provisionToken+" ;; *) exit 1 ;; esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitOrigin := workspace.GitOrigin{Base: origin.Base, CAFile: ca}
	if err := writeCodexWorkingCopyGit(view, filepath.Join(v.clone(), ".git"), v.env["WINIT_REAL_GIT"], os.Args[0], origin.Base+"/"+winitRepo, gitOrigin); err != nil {
		t.Fatal(err)
	}
	v.proc.environ = v.runner(t).Env
	v.env[codexCopyRepository] = winitRepo
	v.env[codexCopyView] = view
	v.env[workspace.GitBaseURLVariable] = origin.Base
	v.env[workspace.GitOriginCAFileVariable] = ca
	v.env["GIT_ASKPASS"] = askpass
	v.env["GIT_TERMINAL_PROMPT"] = "0"
	code, stdout, stderr := v.workingCopy("--branch", branch)
	if code != 0 || stdout != task+"\n" {
		t.Fatalf("managed legion working-copy: exit %d, stdout %q, stderr %q; want the task directory %s", code, stdout, stderr, task)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != edit {
		t.Fatalf("managed replay left task.txt on disk as %q (%v), want %q; stderr %q", body, err, edit, stderr)
	}
	if got := v.commitAt(t, task, "@"); got != current {
		t.Errorf("managed replay moved the compatible revision from %s to %s", current, got)
	}
	for path, want := range map[string]string{"inherited.txt": inherited, "later.txt": later} {
		if body, err := os.ReadFile(filepath.Join(task, path)); err != nil || string(body) != want {
			t.Errorf("after managed replay, %s on disk = %q (%v), want %q", path, body, err, want)
		}
	}
	if notices, err := workspace.RecoveryNotices(task, workingCopyIssue); err != nil || len(notices) != 0 || strings.Contains(stderr, "saved edits from working copy") {
		t.Errorf("managed replay reported a fallback: notices %q (%v), stderr %q", notices, err, stderr)
	}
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
	cmd.Env = append(v.process().environ, "LEGION_WARM_CODEGRAPH=1", "LEGION_AGENT_RUN=a-launcher/tester/3")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stdout.String() != task+"\n" {
		t.Fatalf("legion working-copy in a pod = %v, stdout %q, stderr %q; want exit 0 and the task's working copy %s", err, stdout.String(), stderr.String(), task)
	}
	v.awaitCodegraphBuild(t, task, 1)
	if calls := v.codegraphCalls(t); !slices.Contains(calls, "init") {
		t.Fatalf("the CodeGraph build ran codegraph %q, want its init of the new working copy", calls)
	}
	record, err := os.ReadFile(filepath.Join(filepath.Dir(v.bin), "codegraph.record"))
	if err != nil || !strings.Contains(string(record), `"run":"a-launcher/tester/3"`) {
		t.Errorf("the record of the build was %q (%v), want it to name the run of the agent whose end ends the build", record, err)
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
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", "refs/heads/legion/"+workingCopyIssue, "refs/heads/main")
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

func (v *issueVolume) useRefCreateEndpoint(t *testing.T) {
	t.Helper()
	const url = "https://github.com/acme/widgets.git"
	remote := v.env["WINIT_REMOTE"]
	gitDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
	v.git(t, gitDir, "config", "url."+remote+".insteadOf", url)
	v.git(t, gitDir, "config", "remote.origin.url", url)
	bin := t.TempDir()
	gh := `#!/bin/sh
set -eu
test "$1" = api
shift
ref= sha= method= api=
while test "$#" -gt 0; do
	case "$1" in
		-X|--method) method=$2; shift ;;
		-f|-F|--raw-field|--field) case "$2" in
			ref=*) ref=${2#ref=} ;;
			sha=*) sha=${2#sha=} ;;
			*) exit 4 ;;
		esac; shift ;;
		repos/acme/widgets/git/refs) api=$1 ;;
		*) exit 4 ;;
	esac
	shift
done
test "$method" = POST
test -n "$api" && test -n "$ref" && test -n "$sha"
if test -n "${WINIT_REF_CREATE_RACE-}"; then
	"$WINIT_REAL_GIT" --git-dir="$WINIT_REMOTE" update-ref "$ref" "$WINIT_REF_CREATE_RACE" ""
fi
if test -n "${WINIT_REF_CREATE_ERROR-}"; then
	printf 'gh: %s (HTTP 422)\n' "$WINIT_REF_CREATE_ERROR" >&2
	exit 1
fi
"$WINIT_REAL_GIT" --git-dir="$WINIT_REMOTE" update-ref "$ref" "$sha" ""
printf '{"ref":"%s","object":{"sha":"%s"}}\n' "$ref" "$sha"
`
	if err := execfile.Write(filepath.Join(bin, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = bin + string(filepath.ListSeparator) + v.env["PATH"]
}

func TestWorkingCopyMovesOriginAndTheWorkspaceAfterASquash(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"deleted branch", "kept branch", "ancestor of the merged head"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v, ws, before := mergedIssue(t)
			v.useRefCreateEndpoint(t)
			const branch = "legion/" + workingCopyIssue
			const ref = "refs/heads/" + branch
			gitDir := "--git-dir=" + v.env["WINIT_REMOTE"]
			want := v.remoteCommit(t, "refs/heads/main")
			switch name {
			case "deleted branch":
				v.git(t, gitDir, "update-ref", "-d", ref)
			case "kept branch":
				v.git(t, gitDir, "update-ref", ref, before)
			case "ancestor of the merged head":
				v.git(t, gitDir, "update-ref", ref, before+"^")
			}
			code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", before)
			if code != 0 || stdout != ws+"\n" {
				t.Fatalf("working-copy after squash: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
			}
			if got := v.remoteCommit(t, ref); got != want {
				t.Errorf("origin %s = %s; want squash commit %s", branch, got, want)
			}
			if got := v.commitAt(t, ws, "@-"); got != want {
				t.Errorf("workspace parent = %s; want squash commit %s", got, want)
			}
		})
	}
}

func TestWorkingCopyFallsBackWhenTheMergeBaseBranchDisappears(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantRef string
	}{
		{"recorded default takes precedence over live HEAD", "refs/heads/main"},
		{"live HEAD when recorded default is gone", "refs/heads/release"},
		{"live HEAD when no default was recorded", "refs/heads/release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ws, head := mergedIssue(t)
			v.useRefCreateEndpoint(t)
			const branch = "legion/" + workingCopyIssue
			const ref = "refs/heads/" + branch
			remote := v.env["WINIT_REMOTE"]
			gitDir := "--git-dir=" + remote
			cloneDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
			v.git(t, cloneDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/release", "release.txt", "the live default\n")
			v.git(t, gitDir, "symbolic-ref", "HEAD", "refs/heads/release")
			switch tc.name {
			case "live HEAD when recorded default is gone":
				v.git(t, gitDir, "update-ref", "-d", "refs/heads/main")
				v.git(t, gitDir, "update-ref", "-d", ref)
			case "live HEAD when no default was recorded":
				v.git(t, cloneDir, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
				v.git(t, gitDir, "update-ref", ref, head)
			default:
				v.git(t, gitDir, "update-ref", ref, head)
			}
			want := v.remoteCommit(t, tc.wantRef)

			code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "deleted-merge-base", "--merged-head", head)
			if code != 0 || stdout != ws+"\n" {
				t.Fatalf("working-copy with a deleted merge base: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
			}
			if got := v.remoteCommit(t, ref); got != want {
				t.Errorf("origin %s = %s; want fallback %s at %s", branch, got, tc.wantRef, want)
			}
			if got := v.commitAt(t, ws, "@-"); got != want {
				t.Errorf("workspace parent = %s; want fallback %s at %s", got, tc.wantRef, want)
			}
		})
	}
}

func TestWorkingCopyRefusesToMoveABranchOnAnUnrecognizedOrigin(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", ref, head)

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	if got := v.remoteCommit(t, ref); got != head {
		t.Errorf("unrecognized origin's %s moved from %s to %s", branch, head, got)
	}
	if got := v.commitAt(t, ws, "@-"); got != head {
		t.Errorf("workspace parent = %s; want it left at %s", got, head)
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "origin does not name the GitHub repository acme/widgets") {
		t.Fatalf("working-copy on an unrecognized origin: exit %d, stdout %q, stderr %q; want a repository refusal", code, stdout, stderr)
	}
}

func TestWorkingCopyConfirmsARefCreateRaceBeforeStarting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, message  string
		created, start bool
	}{
		{"concurrent ref exists", "Reference already exists", true, true},
		{"reported ref is absent", "Reference already exists", false, false},
		{"422 for a different reason", "Reference does not point to a valid object", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, ws, head := mergedIssue(t)
			v.useRefCreateEndpoint(t)
			const branch = "legion/" + workingCopyIssue
			const ref = "refs/heads/" + branch
			remote := v.env["WINIT_REMOTE"]
			gitDir := "--git-dir=" + remote
			v.git(t, gitDir, "update-ref", "-d", ref)
			v.commitAddingAFile(t, remote, head, "refs/heads/racing-create", "racing.txt", "someone else's work\n")
			later := v.remoteCommit(t, "refs/heads/racing-create")
			v.env["WINIT_REF_CREATE_ERROR"] = tc.message
			if tc.created {
				v.env["WINIT_REF_CREATE_RACE"] = later
			}

			code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
			if tc.created {
				if got := v.remoteCommit(t, ref); got != later {
					t.Errorf("concurrent ref = %s; want its creator's commit %s", got, later)
				}
			} else if got := v.git(t, gitDir, "for-each-ref", "--format=%(objectname)", ref); got != "" {
				t.Errorf("origin %s = %s; want no ref", branch, got)
			}
			if tc.start {
				if code != 0 || stdout != ws+"\n" {
					t.Fatalf("working-copy after a concurrent create: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
				}
				if got := v.commitAt(t, ws, "@-"); got != later {
					t.Errorf("workspace parent = %s; want the concurrent ref's commit %s", got, later)
				}
			} else {
				if code != 1 || stdout != "" || !strings.Contains(stderr, tc.message) {
					t.Fatalf("working-copy after a failed create: exit %d, stdout %q, stderr %q; want the create error %q", code, stdout, stderr, tc.message)
				}
				if got := v.commitAt(t, ws, "@-"); got != head {
					t.Errorf("workspace parent = %s; want it left at %s", got, head)
				}
			}
		})
	}
}

func TestWorkingCopyCreatesMissingBranchesAtTheRequestedStart(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"legion/" + workingCopyIssue, "legion/" + workingCopyIssue + ".a"} {
		for _, from := range []bool{false, true} {
			name := branch + "/default"
			if from {
				name = branch + "/from"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				v := newIssueVolume(t).withRemote(t, "main")
				remote := v.env["WINIT_REMOTE"]
				ws := v.issueCopy(t)
				v.useRefCreateEndpoint(t)
				v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/release", "release.txt", "the new default\n")
				v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/input", "input.txt", "the task input\n")
				v.git(t, "--git-dir="+remote, "symbolic-ref", "HEAD", "refs/heads/release")
				want := v.remoteCommit(t, "refs/heads/release")
				other := v.remoteCommit(t, "refs/heads/input")
				args := []string{"--branch", branch}
				if from {
					want, other = other, want
					args = append(args, "--from", want)
				}
				dir := ws
				if strings.HasSuffix(branch, ".a") {
					dir = filepath.Join(filepath.Dir(ws), strings.ToLower(workingCopyIssue)+".a")
				}
				assertStart := func(args ...string) {
					t.Helper()
					code, stdout, stderr := v.workingCopy(args...)
					if code != 0 || stdout != dir+"\n" {
						t.Fatalf("working-copy %q: exit %d, stdout %q, stderr %q; want %s", args, code, stdout, stderr, dir)
					}
					if got := v.remoteCommit(t, "refs/heads/"+branch); got != want {
						t.Errorf("origin %s = %s; want %s", branch, got, want)
					}
					if got := v.commitAt(t, dir, "@-"); got != want {
						t.Errorf("working-copy parent = %s; want %s", got, want)
					}
				}
				assertStart(args...)
				assertStart("--branch", branch, "--from", other)
			})
		}
	}
}

func TestWorkingCopyKeepsLaterWorkAfterASquash(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	v.useRefCreateEndpoint(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], head, ref, "later.txt", "work after the merged head\n")
	later := v.remoteCommit(t, ref)

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	if code != 0 || stdout != ws+"\n" {
		t.Fatalf("working-copy after later work: exit %d, stdout %q, stderr %q; want %s", code, stdout, stderr, ws)
	}
	if got := v.remoteCommit(t, ref); got != later {
		t.Errorf("origin %s = %s; want later work %s", branch, got, later)
	}
	if got := v.commitAt(t, ws, "@-"); got != later {
		t.Errorf("workspace parent = %s; want later work %s", got, later)
	}
}

func TestWorkingCopyDoesNotOverwriteAPushAfterItReadsTheBranch(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	v.useRefCreateEndpoint(t)
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	remote := v.env["WINIT_REMOTE"]
	v.git(t, "--git-dir="+remote, "update-ref", ref, head)
	v.commitAddingAFile(t, remote, head, "refs/heads/racing-push", "racing.txt", "work pushed meanwhile\n")
	later := v.remoteCommit(t, "refs/heads/racing-push")
	squash := v.remoteCommit(t, "refs/heads/main")
	bin := t.TempDir()
	witness := filepath.Join(t.TempDir(), "racing-head")
	script := `#!/bin/sh
set -eu
if [ "$2" = push ]; then
	"$WINIT_REAL_GIT" --git-dir="$WINIT_REMOTE" update-ref "$WINIT_RACE_REF" "$WINIT_RACE_HEAD"
	printf '%s\n' "$WINIT_RACE_HEAD" > "$WINIT_RACE_WITNESS"
fi
GIT_ALLOW_PROTOCOL="${GIT_ALLOW_PROTOCOL-}:file" exec "$WINIT_REAL_GIT" "$@"
`
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = bin + string(filepath.ListSeparator) + v.env["PATH"]
	v.env["WINIT_RACE_REF"] = ref
	v.env["WINIT_RACE_HEAD"] = later
	v.env["WINIT_RACE_WITNESS"] = witness

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	injected, err := os.ReadFile(witness)
	if err != nil || strings.TrimSpace(string(injected)) != later {
		t.Fatalf("fixture did not push the racing head %s: witness %q, error %v", later, injected, err)
	}
	if got := v.remoteCommit(t, ref); got != later {
		if got == squash {
			t.Errorf("origin %s overwrote the racing push with the squash commit %s", branch, got)
		} else {
			t.Errorf("origin %s = %s; want the push that raced the lease, %s", branch, got, later)
		}
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "stale info") {
		t.Fatalf("working-copy raced a push: exit %d, stdout %q, stderr %q; want a stale lease refusal", code, stdout, stderr)
	}
	if got := v.commitAt(t, ws, "@-"); got != head {
		t.Errorf("workspace parent = %s after the refused push; want %s", got, head)
	}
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
	const branch = "legion/" + workingCopyIssue
	const ref = "refs/heads/" + branch
	v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", ref, head)
	left := filepath.Join(ws, "left.txt")
	if err := os.WriteFile(left, []byte("work no bookmark holds\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := v.workingCopy("--branch", branch, "--base", "main", "--merged-head", head)
	work := v.commitAt(t, ws, "@")
	if code != 1 || stdout != "" || !strings.HasPrefix(stderr, "legion working-copy: ") ||
		!strings.Contains(stderr, work) || !strings.Contains(stderr, "bookmark create") {
		t.Fatalf("legion working-copy over work left behind = exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the work %s and the jj command that saves it", code, stdout, stderr, work)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the refused start moved the working copy onto %s, want it left on %s", parent, head)
	}
	if got := v.remoteCommit(t, ref); got != head {
		t.Fatalf("the refused start moved origin %s to %s, want it left on %s", branch, got, head)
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
		{name: "--from with --base", args: []string{"--branch", "legion/" + workingCopyIssue, "--from", head, "--base", "main", "--merged-head", head}, code: 2, says: "--from"},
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
