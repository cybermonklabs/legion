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
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workingCopyIssue = "DEMO-1"

// workingCopyAgent is the agent session whose working copies these tests make.
const workingCopyAgent = "implementer"

// issueCopy provisions DEMO-1's workspace on v, as an issue pod's workspace-init does, and gives
// the volume's environment what a role of the issue holds instead: LEGION_WORKSPACE naming that
// workspace, LEGION_AGENT naming the role's agent session (workingCopyAgent), and no provisioning
// credential. The clone's origin becomes the volume's remote, since the role's own git, which
// fetches from origin, maps no GitHub address there.
func (v *issueVolume) issueCopy(t *testing.T) string {
	t.Helper()
	v.provisionEnv()
	v.provisioned(t, workingCopyIssue)
	delete(v.env, provisionTokenFileEnv)
	v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "remote", "set-url", "origin", v.env["WINIT_REMOTE"])
	ws := v.workspace(workingCopyIssue)
	v.env["LEGION_WORKSPACE"] = ws
	v.env[workspace.AgentEnv] = workingCopyAgent
	return ws
}

// ownCopy makes workingCopyAgent's own working copy of issue's branch beside the issue's workspace
// ws, as its `legion working-copy --branch legion/<issue>` makes it, with no CodeGraph build, and
// answers its directory.
func (v *issueVolume) ownCopy(t *testing.T, ws, issue string) string {
	t.Helper()
	v.allowFileTransport(t)
	v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "remote", "set-url", "origin", v.env["WINIT_REMOTE"])
	jj, okJJ := lookpath.On(v.env["PATH"], "jj")
	git, okGit := lookpath.On(v.env["PATH"], "git")
	if !okJJ || !okGit {
		t.Fatalf("no jj or git on the volume's PATH %s", v.env["PATH"])
	}
	ctx := testwait.Context(t)
	own, err := workspace.ProvisionTask(ctx, ctx, v.process().runner(time.Minute, map[string]string{"git": git, "jj": jj}), ws, "legion/"+issue, workingCopyAgent, func(line string) { t.Log(line) })
	if err != nil {
		t.Fatalf("make the session's working copy of legion/%s: %v", issue, err)
	}
	return own.Dir
}

// remoteCommit is the commit ref names in the volume's remote.
func (v *issueVolume) remoteCommit(t *testing.T, ref string) string {
	t.Helper()
	return v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "rev-parse", ref)
}

// commitAt is the commit rev names in the working copy dir, read without a snapshot, so the read
// changes nothing it reads.
func (v *issueVolume) commitAt(t *testing.T, dir, rev string) string {
	t.Helper()
	return v.jj(t, "log", "-r", rev, "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", dir)
}

// lastOperation is the newest operation of the repository whose working copy dir is: a command
// that changed nothing jj records leaves it as it was.
func (v *issueVolume) lastOperation(t *testing.T, dir string) string {
	t.Helper()
	return v.jj(t, "op", "log", "--no-graph", "--limit", "1", "-T", "id", "--ignore-working-copy", "-R", dir)
}

// workingCopy runs `legion working-copy args…` inside this test process with the volume's
// environment, as a role of the issue runs it.
func (v *issueVolume) workingCopy(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = runIn(context.Background(), append([]string{"legion", "working-copy"}, args...), &out, &errs, v.process())
	return code, out.String(), errs.String()
}

// mergedIssue is workingCopyAgent's own working copy of DEMO-1's branch, at the pull request head
// that adds change.txt, and the remote after that pull request was squash-merged into main and the
// branch was made again at main for the issue's next change: the copy's bookmark on origin moved by
// the merge. It answers the volume, the working copy and the pull request's head.
func mergedIssue(t *testing.T) (v *issueVolume, ws, head string) {
	t.Helper()
	v = newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/legion/"+workingCopyIssue, "change.txt", "the change\n")
	head = v.remoteCommit(t, "refs/heads/legion/"+workingCopyIssue)
	ws = v.ownCopy(t, v.issueCopy(t), workingCopyIssue)
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the provisioned working copy stands on %s, want the branch's head %s", parent, head)
	}
	squash := v.git(t, "--git-dir="+remote, "commit-tree", head+"^{tree}", "-p", "refs/heads/main", "-m", "the change (#1)")
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/main", squash)
	v.git(t, "--git-dir="+remote, "update-ref", "refs/heads/legion/"+workingCopyIssue, squash)
	return v, ws, head
}

// A next change's first task names `legion working-copy --branch legion/<KEY> --base <base>
// --merged-head <head>`: run by a session whose own copy of the issue's branch stands on the head
// before the merge moved the branch on origin, it starts that copy on the branch's new head and
// prints the move.
func TestWorkingCopyStartsTheIssueCopyAtItsBranchAfterAMerge(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	from := v.commitAt(t, ws, "@")
	merged := v.remoteCommit(t, "refs/heads/main")

	code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue, "--base", "main", "--merged-head", head)
	want := fmt.Sprintf("The working copy %s moved from commit %s to %s, the head of legion/%s after the merge.\n", ws, from, merged, workingCopyIssue)
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("legion working-copy = exit %d, stdout %q, stderr %q; want exit 0 and %q", code, stdout, stderr, want)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != merged {
		t.Fatalf("the working copy stands on %s after the start, want the merged branch's head %s", parent, merged)
	}
}

// The configured budget reaches both copy preparation and the next-change move. Only the final
// jj new waits: with the compiled default instead of the role's budget it would finish and
// leave the copy on the next change's head.
func TestWorkingCopyUsesTheRolesSlowCommandTimeout(t *testing.T) {
	t.Parallel()
	v, ws, head := mergedIssue(t)
	roleBin := t.TempDir()
	moving := filepath.Join(roleBin, "moving")
	jj := `#!/bin/sh
if [ "$1" = new ]; then
	touch "$WINIT_MOVING" && sleep 6 || exit 1
fi
exec "$WINIT_REAL_JJ" "$@"
`
	if err := execfile.Write(filepath.Join(roleBin, "jj"), []byte(jj), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = roleBin + string(filepath.ListSeparator) + v.env["PATH"]
	v.env["WINIT_MOVING"] = moving
	v.env["LEGION_SLOW_COMMAND_TIMEOUT"] = "4s"
	newRunner := v.proc.newRunner
	var prepBudget time.Duration
	v.proc.newRunner = func(env []string, timeout time.Duration, tools map[string]string) workspace.Runner {
		prepBudget = timeout
		return newRunner(env, timeout, tools)
	}

	code, stdout, stderr := v.workingCopy("--branch", "legion/"+workingCopyIssue, "--base", "main", "--merged-head", head)
	if prepBudget != 4*time.Second {
		t.Errorf("copy preparation used %s, want the role's 4 s budget", prepBudget)
	}
	if _, err := os.Stat(moving); err != nil {
		t.Fatalf("next-change start never reached jj new: %v; exit %d, stdout %q, stderr %q", err, code, stdout, stderr)
	}
	if code != 1 || stdout != "" || !strings.Contains(stderr, "Command timed out after 4 s") {
		t.Errorf("next-change start = exit %d, stdout %q, stderr %q; want its 4 s timeout", code, stdout, stderr)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Errorf("the timed-out start moved the working copy to %s, want it left on %s", parent, head)
	}
}

// Work in the session's own working copy that no bookmark holds would be lost once a move left it
// behind, so the start refuses: it names that work, the jj command that saves it, and requires
// coordination with the owning architect before the role moves or retries.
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
		!strings.Contains(stderr, work) || !strings.Contains(stderr, "bookmark create") ||
		!strings.Contains(stderr, "owning architect") || !strings.Contains(stderr, "before moving or retrying") ||
		strings.Contains(stderr, "then start again") {
		t.Fatalf("legion working-copy over work left behind = exit %d, stdout %q, stderr %q; want exit 1 and a refusal naming the work %s, the jj command that saves it, and coordination with the architect", code, stdout, stderr, work)
	}
	if parent := v.commitAt(t, ws, "@-"); parent != head {
		t.Fatalf("the refused start moved the working copy onto %s, want it left on %s", parent, head)
	}
	if body, err := os.ReadFile(left); err != nil || string(body) != "work no bookmark holds\n" {
		t.Fatalf("the work left behind reads %q, %v after the refusal, want it as it was written", body, err)
	}
}

// A task on a branch of its own names `legion working-copy --branch legion/<KEY>.<part>`: it makes
// the session's own working copy of that branch beside the issue's workspace, on the branch as
// origin has it, prints its directory, and starts the copy's CodeGraph build, which runs detached in this binary's
// `worker-shim host warm-codegraph-run` and logs to the role's TMPDIR. A second run finds the
// copy whole, changes nothing jj records and prints the same directory.
//
// The command runs as the built `legion`: the build it starts runs the binary it runs in, which
// inside this test process would be the test binary.
func TestWorkingCopyMakesATaskCopyAndAgainChangesNothing(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	v := newIssueVolume(t).withRemote(t, "main")
	branch := "legion/" + workingCopyIssue + ".a"
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/"+branch, "task.txt", "the task\n")
	taskHead := v.remoteCommit(t, "refs/heads/"+branch)
	ws := v.issueCopy(t)
	task := sessionCopy(ws, workingCopyIssue+".a", workingCopyAgent)
	// A task copy's fetch runs under provisioning's runner, which allows git the https transport
	// alone (GIT_ALLOW_PROTOCOL), the one a pod's origin is reached by. The git first on this
	// role's PATH allows the file transport too, which the volume's remote is reached by.
	roleBin := t.TempDir()
	allowFile := "#!/bin/sh\nGIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\" exec \"$WINIT_REAL_GIT\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(roleBin, "git"), []byte(allowFile), 0o700); err != nil {
		t.Fatal(err)
	}
	v.env["PATH"] = roleBin + string(filepath.ListSeparator) + v.env["PATH"]

	run := func(round int) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), legion, "working-copy", "--branch", branch)
		cmd.Dir = ws
		cmd.Env = v.process().environ
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if err != nil || stdout.String() != task+"\n" || stderr.String() != "" {
			t.Fatalf("legion working-copy run %d = %v, stdout %q, stderr %q; want exit 0 and the task's working copy %s", round, err, stdout.String(), stderr.String(), task)
		}
		v.awaitCodegraphBuild(t, task, round)
	}

	run(1)
	if parent := v.commitAt(t, task, "@-"); parent != taskHead {
		t.Fatalf("the task's working copy stands on %s, want the head of %s on origin, %s", parent, branch, taskHead)
	}
	if body, err := os.ReadFile(filepath.Join(task, "task.txt")); err != nil || string(body) != "the task\n" {
		t.Fatalf("the task's working copy holds task.txt as %q, %v; want the branch's file", body, err)
	}
	if calls := v.codegraphCalls(t); !slices.Contains(calls, "init") {
		t.Fatalf("the CodeGraph build ran codegraph %q, want its init of the new working copy", calls)
	}
	operation, at := v.lastOperation(t, task), v.commitAt(t, task, "@")

	run(2)
	if again, atAgain := v.lastOperation(t, task), v.commitAt(t, task, "@"); again != operation || atAgain != at {
		t.Fatalf("the second run moved the repository from operation %s to %s and the working copy from %s to %s, want neither moved", operation, again, at, atAgain)
	}
}

// awaitCodegraphBuild waits for the round-th detached CodeGraph build of the working copy dir to
// end: its line in the log the build keeps in the role's TMPDIR, and its lease released, after
// which the build writes nothing more in the working copy.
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

// A call with no --branch names no working copy, and is refused as a usage error before any jj
// runs.
func TestWorkingCopyWithoutABranchIsAUsageRefusal(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t)
	v.env["LEGION_WORKSPACE"] = v.workspace(workingCopyIssue)

	code, stdout, stderr := v.workingCopy("--base", "main", "--merged-head", strings.Repeat("a", 40))
	if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "legion working-copy: ") || !strings.Contains(stderr, "--branch") ||
		!strings.HasSuffix(stderr, "Run 'legion working-copy --help' for usage.\n") {
		t.Fatalf("legion working-copy with no --branch = exit %d, stdout %q, stderr %q; want exit 2 and its usage refusal naming --branch", code, stdout, stderr)
	}
	if calls := v.jjCalls(t); calls != nil {
		t.Fatalf("the refused call ran jj %q, want none", calls)
	}
}
