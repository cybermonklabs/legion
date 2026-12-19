package shim_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Which lock each of the shim's three frames in a working copy holds, and what it runs there, in
// order, for each working copy it can run in (workspace_lock.go). The working copies are the
// issue's own (LEGION_WORKSPACE), a task's working copy that the adoption makes, and a task's
// working copy that is already there, beside the issue's (adoptionDir).
//
//	                     the issue's        a task's new            a task's existing
//	adoption             W wait, then A     T wait, then Pn, A      T wait (4), then Pe, A
//	workspace read       W wait, then R     see (1)                 see (2)
//	start at the branch  W wait, then S     cannot happen (3)       cannot happen (3)
//
// The locks:
//
//   - W is the workspace lock, the flock of <working copy>/.jj/legion-workspace.lock
//     (lockWorkspace), a wait bounded by the frame's budget.
//   - T is the lock of the task's working copy, the flock of <task's working copy>.lock
//     (lockTaskCopy, workspace.LockTaskCopy), a wait bounded by the adoption's budget, taken before
//     any jj or git command on that working copy and held until the adoption's last command has
//     ended. The adoption in a task's working copy takes no W at all. Every provision of a task's
//     working copy runs under the T its adoption holds, and takes no T of its own.
//
// What runs, in order:
//
//   - A, the adoption's run in its working copy (runAdoption): jj's working-copy lock awaited
//     (awaitWorkingCopy); the freshness check, with no snapshot (readFreshness); `jj workspace
//     update-stale` only where that check reads the working copy stale, within the budget less its
//     reserve (bringUpToDate), naming each commit it leaves the unrecorded edits in; the read of
//     whether @ is described (describedArgs); the metaedit (adoptionArgs) or `jj new`; jj's
//     working-copy lock awaited again and the check after the change, for up to adoptionRounds
//     rounds. Every jj command of it but the update runs with --ignore-working-copy. No frame runs
//     `jj workspace update-stale` without that check, but for the one exception in Pe.
//   - Pn, the provision of a new working copy (workspace.ProvisionLockedTask): the clone's lock
//     (a wait, CloneLock); `jj git fetch` of the task's branch into the clone; `jj workspace add`
//     with no file and the checkout marker (createWorkspace); the git worktree entry locked; the
//     clone's lock let go; `jj sparse reset` for workspace.CheckoutTimeout under the shim's command
//     context, and the marker removed.
//   - Pe, the provision of a working copy that is there (workspace.ProvisionLockedTask): the clone's
//     lock (a wait); `jj sparse list --ignore-working-copy` (workspace.CheckedOut), with a leftover
//     marker removed from a whole working copy, or a marked unfinished one reset and made again as
//     in Pn; the git worktree entry restored where a prune deleted it, and locked; the clone's lock
//     let go; and, only where the checkout did not finish and the working copy was not reset,
//     `jj workspace update-stale`, then `jj sparse reset`. That update is the one exception to "no
//     update-stale without the freshness check": the one `jj workspace update-stale` of any frame
//     that runs with no check before it. It is safe, since such a working copy holds no sparse
//     pattern, so no file of its tree is on disk and no edit can be lost to the update; and it is
//     needed, since `jj sparse reset` refuses a stale working copy. A whole working copy gets no
//     `jj workspace update-stale` from Pe: A updates it where its check reads it stale.
//   - R, the workspace read (readWorkspaceWork), in the issue's working copy under its W:
//     `jj workspace list --ignore-working-copy`; then, for each task's working copy that is there,
//     T as a try (workspace.SnapshotTaskWorkingCopies), and where the try takes it `jj log -r @`
//     in that working copy, a snapshot, with T let go after it; then workspace.ReadWork's snapshot
//     of the issue's working copy and its list of the work commits with --ignore-working-copy.
//   - S, the start at the branch (runStartAtBranch): workspace.StartAtBranch's commands in the
//     issue's working copy, a snapshot, the fetch and `jj new` among them.
//
// The cells:
//
//  1. The read runs in a task's working copy only inside R, holding the issue's W, and there it only
//     tries T. A working copy the adoption is making is under that adoption's T, so the try fails
//     and the read refuses, naming the working copy and its lock, with no command run there; one
//     that is not registered yet, or has no directory, is not read, and nothing runs in it.
//  2. As in (1): T as a try, under the issue's W. Where the try takes it, `jj log -r @` snapshots
//     the working copy and T is let go; where an adoption in it holds T, through its provision and
//     its own run, the read refuses with no command run there, a read that cannot be made: the
//     daemon keeps the pod but in an update round over a drift that breaks it.
//  3. The start runs only in the issue's working copy: startsAtBranch refuses any branch but the
//     issue's own before any lock is taken and before any command runs, so no start reaches a
//     task's working copy, new or existing.
//  4. Every role of a task works that task's one working copy, so two roles' adoptions of it can
//     overlap. The second waits for T, holding nothing and running no jj or git command there,
//     until the first has let T go after its last command; it then runs Pe and A as the first did,
//     on the working copy the first left: where the first's update left the unrecorded edits in a
//     commit, the first's answer names it, and no edit is lost.
//
// No frame waits for a lock of the shim's while it holds another: the read holds W and only tries
// T, the adoption in a task's working copy holds T alone, and the adoption and the start in the
// issue's working copy hold W alone. The adoption in a task's working copy waits for the clone's
// lock while it holds T, as every provision of a task's working copy does, and nothing that holds
// the clone's lock waits for T.

// taskCopy is the working copy of a task of a taskPod, at the directory workspace.TaskDir names
// for its branch. jj is the pod's own jj, which the test's own commands run by its path: never the
// recording jj a row puts first on PATH for the shim.
type taskCopy struct {
	pod         *taskPod
	branch, dir string
	jj          string
}

// taskCopyOf is the working copy of branch, which this makes nothing of.
func taskCopyOf(t *testing.T, pod *taskPod, branch string) taskCopy {
	t.Helper()
	jj, err := exec.LookPath("jj")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := workspace.TaskDir(pod.issue, branch)
	if err != nil {
		t.Fatal(err)
	}
	return taskCopy{pod: pod, branch: branch, dir: dir, jj: jj}
}

// newTaskCopy makes the working copy of branch through the shim p, whose first adoption of the
// branch makes it, as the daemon's first adoption of the task makes it, and fails the test unless
// that adoption succeeds.
func newTaskCopy(t *testing.T, pod *taskPod, p *peer, branch string) taskCopy {
	t.Helper()
	c := taskCopyOf(t, pod, branch)
	if got := pod.adopt(t, p, branch); !got.OK {
		t.Fatalf("the first adoption of %s, which makes its working copy, answered %#v", branch, got)
	}
	return c
}

// rewriteFromTheIssue has another workspace of the clone, the issue's own, rebase the working-copy
// commit of c onto a change of its own on the task's branch, a new file, which changes that
// commit's tree, so jj reads c's working copy stale; it fails the test unless jj does. It runs the
// jj of PATH, so a row calls it before it puts a recording jj there.
func (c taskCopy) rewriteFromTheIssue(t *testing.T) {
	t.Helper()
	pod := c.pod
	at := c.run(t, "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	pod.jj(t, pod.issue, "new", pod.heads[c.branch])
	if err := os.WriteFile(filepath.Join(pod.issue, "other.txt"), []byte("another role's file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pod.jj(t, pod.issue, "describe", "-m", "another role's change")
	other := pod.jj(t, pod.issue, "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", "commit_id")
	pod.jj(t, pod.issue, "rebase", "-r", at, "-d", other)
	if status, err := c.try(t, "status"); err == nil || !strings.Contains(status, "The working copy is stale") {
		t.Fatalf("jj status in the working copy of %s after the other workspace's rebase ended %v and printed:\n%s\nwant the stale working copy every ordinary command meets: the row's own premise", c.branch, err, status)
	}
}

// pruneGitWorktree deletes the git worktree entry of the working copy, the directory under the
// clone's .git that the working copy's .git file names, as a bare `git worktree prune` from a
// process that could not see the working copy deletes it, and fails the test unless git then
// fails in the working copy.
func (c taskCopy) pruneGitWorktree(t *testing.T) {
	t.Helper()
	pointer, err := os.ReadFile(filepath.Join(c.dir, ".git"))
	if err != nil {
		t.Fatalf("the working copy of %s has no .git file naming its git worktree entry: %v", c.branch, err)
	}
	entry, ok := strings.CutPrefix(strings.TrimSpace(string(pointer)), "gitdir: ")
	if !ok {
		t.Fatalf("%s/.git names no git worktree: %q", c.dir, pointer)
	}
	if !filepath.IsAbs(entry) {
		entry = filepath.Join(c.dir, entry)
	}
	if err := os.RemoveAll(entry); err != nil {
		t.Fatal(err)
	}
	if out, err := fixturegit.Isolated(t, c.pod.home).Try(c.dir, "git", "rev-parse", "HEAD"); err == nil {
		t.Fatalf("git rev-parse HEAD in the working copy of %s answered %q after its git worktree entry %s went, want git to fail there: the row's own premise", c.branch, out, entry)
	}
}

// run runs one of the test's own jj commands in the working copy, as the pod's user, and answers
// its standard output, failing the test when it fails.
func (c taskCopy) run(t *testing.T, args ...string) string {
	t.Helper()
	return c.pod.run(t, c.dir, append([]string{c.jj}, args...))
}

// try is run for a command whose failure the caller reads: its combined output and its error.
func (c taskCopy) try(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return fixturegit.Isolated(t, c.pod.home).With("JJ_USER="+c.pod.user, "JJ_EMAIL="+c.pod.email).Try(c.dir, append([]string{c.jj}, args...)...)
}

// write writes each of files in the working copy, by its path there, with no jj command after it.
func (c taskCopy) write(t *testing.T, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(c.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// recordJJ puts a recording jj of the pod's jj (recordingJJ) first on PATH, where the shim finds
// the jj each command of its next frames runs, the provision's among them, and answers its log.
func (c taskCopy) recordJJ(t *testing.T, cases string) string {
	t.Helper()
	bin, log := recordingJJ(t, c.jj, cases)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// snapshots is how many operations of the pod's repository snapshotted a working copy.
func (c taskCopy) snapshots(t *testing.T) int {
	t.Helper()
	log := c.run(t, "--ignore-working-copy", "op", "log", "--no-graph", "-T", `description ++ "\n"`, "--color=never")
	return strings.Count(log+"\n", "snapshot working copy\n")
}

// requireAdopted fails the test unless the adoption answered got with success, the role's next
// ordinary jj command finds the working copy fresh, and @ is undescribed and authored by the frame's
// identity. log is the adopting shim's log.
func (c taskCopy) requireAdopted(t *testing.T, got shimwire.AdoptWorkingCopyResult, log *syncBuffer) {
	t.Helper()
	c.requireAdoptedBy(t, got, adoptEmail, log)
}

// requireAdoptedBy is requireAdopted for a frame whose identity's email is email.
func (c taskCopy) requireAdoptedBy(t *testing.T, got shimwire.AdoptWorkingCopyResult, email string, log *syncBuffer) {
	t.Helper()
	if !got.OK {
		t.Fatalf("the adoption of %s answered %#v, want success; log:\n%s", c.branch, got, log)
	}
	if status, err := c.try(t, "status"); err != nil || strings.Contains(strings.ToLower(status), "stale") {
		t.Errorf("jj status in the working copy of %s after the adoption ended %v and printed:\n%s\nwant exit 0 and no stale working copy", c.branch, err, status)
	}
	if at := c.run(t, "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", `description ++ "|" ++ author.email()`); at != "|"+email {
		t.Errorf("@ of the working copy of %s after the adoption is %q (description|author), want an undescribed commit authored by %s", c.branch, at, email)
	}
}

// requireEditsHeld fails the test unless the answer got names one commit, which holds each of
// edits, a file's path in the working copy and the body the role wrote there, and no file of
// edits is still on disk as the role wrote it. log is the adopting shim's log.
func (c taskCopy) requireEditsHeld(t *testing.T, got shimwire.AdoptWorkingCopyResult, edits map[string]string, log *syncBuffer) {
	t.Helper()
	if len(got.EditsCommits) != 1 {
		t.Fatalf("the answer names %q, want the one commit that holds the edits no jj command recorded; log:\n%s", got.EditsCommits, log)
	}
	commit := got.EditsCommits[0]
	for name, body := range edits {
		if held := c.run(t, "--ignore-working-copy", "file", "show", "-r", commit, "--", name); held != strings.TrimSpace(body) {
			t.Errorf("commit %s holds %s as %q, want the edit %q that no jj command recorded", commit, name, held, strings.TrimSpace(body))
		}
		if onDisk, err := os.ReadFile(filepath.Join(c.dir, name)); err == nil && string(onDisk) == body {
			t.Errorf("%s is still on disk as the role wrote it: want the edit only in %s", name, commit)
		}
	}
}

// A task's working copy that is there and stale loses no edit to an update no answer names. A
// role left a changed tracked file and a new file on disk with no jj command after them, and
// another workspace of the clone, the issue's own, rebased the task's working-copy commit onto a
// change of its own, so jj reads the working copy stale. The adoption of the task's branch answers
// success and names one commit, which holds both edits; the one `jj workspace update-stale` runs
// after the adoption's freshness check has read the working copy, as the adoption's own update, and
// the role's next `jj status` finds the working copy fresh, with @ undescribed and authored by the
// frame's identity.
//
// Its control is the provision's update run on every working copy that is there (`exists &&
// unfinished` read as `exists` in workspace.ProvisionLockedTask). The update then runs before the
// freshness check, which reads the working copy fresh, and the edits are in a commit the answer
// does not name: the row fails.
func TestTheAdoptionOfAStaleTasksWorkingCopyNamesTheCommitThatHoldsItsEdits(t *testing.T) {
	useCommandBudget(t)
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	p, shim := pod.shimAt(t, pod.issue, nil)
	c := newTaskCopy(t, pod, p, "legion/INFRA-1.d")
	c.rewriteFromTheIssue(t)
	edits := map[string]string{"f.txt": "f, edited by a role\n", "new.txt": "a file no jj command recorded\n"}
	c.write(t, edits)
	log := c.recordJJ(t, "")

	got := pod.adopt(t, p, c.branch)
	ran := commandsRan(t, log)
	t.Logf("the shim answered %+v; jj ran:\n%s", got, strings.Join(ran, "\n"))
	if !got.OK {
		t.Fatalf("the adoption of %s answered %#v, want success; log:\n%s", c.branch, got, shim.log)
	}
	if n := countLines(ran, "workspace update-stale"); n != 1 {
		t.Errorf("jj workspace update-stale ran %d time(s), want once, the adoption's own", n)
	}
	check := slices.IndexFunc(ran, func(command string) bool { return strings.Contains(command, " debug working-copy ") })
	update := slices.IndexFunc(ran, func(command string) bool { return strings.Contains(command, "workspace update-stale") })
	if check < 0 || update < check {
		t.Errorf("jj workspace update-stale ran at %d and the freshness check's first read at %d, want the update after that check read the working copy stale", update, check)
	}
	c.requireEditsHeld(t, got, edits, shim.log)
	c.requireAdopted(t, got, shim.log)
}

// A task's working copy whose checkout did not run, and that another workspace's rewrite then made
// stale, is checked out by the next adoption, which then runs in it. The working copy is
// registered with no file (`--sparse-patterns empty`), as workspace.ProvisionLockedTask leaves it
// when the adoption's budget or a stop of the shim cuts its checkout short, and carries no checkout
// marker, so the provision checks it out where it stands rather than make it again: its one
// update-stale with no freshness check before it (Pe). The adoption answers success naming no
// commit, the files of the rewritten working-copy commit are on disk, the branch's and the other
// workspace's, and the role's next `jj status` finds the working copy fresh, with @ undescribed
// and authored by the frame's identity.
//
// Its control is the provision's update of such a working copy removed (`exists && unfinished`
// read as `false` in workspace.ProvisionLockedTask): the checkout then meets the stale working
// copy, and the row fails.
func TestTheAdoptionChecksOutAStaleTasksWorkingCopyWhoseCheckoutDidNotRun(t *testing.T) {
	useCommandBudget(t)
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	c := taskCopyOf(t, pod, "legion/INFRA-1.d")
	pod.jj(t, pod.clone, "git", "fetch", "--branch", c.branch)
	pod.jj(t, pod.clone, "bookmark", "track", c.branch+"@origin")
	pod.jj(t, pod.clone, "workspace", "add", c.dir, "--name", filepath.Base(c.dir), "--revision", pod.heads[c.branch], "--sparse-patterns", "empty")
	c.rewriteFromTheIssue(t)
	if _, err := os.Stat(filepath.Join(c.dir, "d.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the registered working copy of %s holds d.txt before any adoption (%v), want no file: the row's own premise", c.branch, err)
	}
	p, shim := pod.shimAt(t, pod.issue, nil)

	got := pod.adopt(t, p, c.branch)
	if !got.OK || len(got.EditsCommits) != 0 {
		t.Fatalf("the adoption of %s answered %#v, want success naming no commit; log:\n%s", c.branch, got, shim.log)
	}
	for _, file := range []string{"f.txt", "d.txt", "other.txt"} {
		if _, err := os.Stat(filepath.Join(c.dir, file)); err != nil {
			t.Errorf("the working copy of %s holds no %s after the adoption (%v), want its checkout finished at the rewritten commit", c.branch, file, err)
		}
	}
	c.requireAdopted(t, got, shim.log)
}

// A task's working copy that is there and stale, and whose git worktree entry a prune deleted,
// loses no edit either, and leaves git's HEAD at @'s parent. A role left a changed tracked file
// and a new file on disk with no jj command after them, another workspace of the clone rebased the
// working-copy commit, and the entry went, as a bare `git worktree prune` from a process that
// could not see the working copy deletes it. The provision restores the entry before the
// adoption's update (restoreGitWorktree), and the adoption answers success naming one commit,
// which holds both edits; git's HEAD in the working copy (`git rev-parse HEAD`) is then @'s
// parent, and the role's next `jj status` finds the working copy fresh, with @ undescribed and
// authored by the frame's identity.
//
// Its control is the restore of the git worktree entry left out of the adoption's provision (the
// call of restoreGitWorktree removed from workspace.ProvisionLockedTask), which fails the row.
func TestTheAdoptionOfAStaleTasksWorkingCopyWhoseGitWorktreeEntryWasPrunedNamesTheCommitThatHoldsItsEdits(t *testing.T) {
	useCommandBudget(t)
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	p, shim := pod.shimAt(t, pod.issue, nil)
	c := newTaskCopy(t, pod, p, "legion/INFRA-1.d")
	c.rewriteFromTheIssue(t)
	edits := map[string]string{"f.txt": "f, edited by a role\n", "new.txt": "a file no jj command recorded\n"}
	c.write(t, edits)
	c.pruneGitWorktree(t)

	got := pod.adopt(t, p, c.branch)
	if !got.OK {
		t.Fatalf("the adoption of %s answered %#v, want success; log:\n%s", c.branch, got, shim.log)
	}
	c.requireEditsHeld(t, got, edits, shim.log)
	head, err := fixturegit.Isolated(t, pod.home).Try(c.dir, "git", "rev-parse", "HEAD")
	parent := c.run(t, "--ignore-working-copy", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	if head = strings.TrimSpace(head); err != nil || head != parent {
		t.Errorf("git rev-parse HEAD in the working copy of %s after the adoption answered %q (%v), want @'s parent %s", c.branch, head, err, parent)
	}
	c.requireAdopted(t, got, shim.log)
}

// The workspace read's snapshot of a task's working copy never runs beside an adoption there.
// The adoption of the task's branch holds the lock of the task's working copy across its whole
// run, and a gated jj holds it at its metaedit. A workspace read sent then to another role's shim
// of the issue, which holds the issue's workspace lock and only tries the task's lock, refuses,
// naming that lock, and runs no snapshot of the task's working copy. Let go, the adoption answers
// success, the role's next `jj status` finds the working copy fresh, and @ is undescribed and
// authored by the frame's identity: the previous role's author, which a test command put on @, is
// gone, and an edit on disk that a snapshot of the read's would have taken in is left for the role.
//
// Its controls are the lock let go by the adoption once its provision has returned (adoptionDir
// calling the release right after workspace.ProvisionLockedTask), and the try of the lock removed
// from workspace.SnapshotTaskWorkingCopies: either way the read's try takes the lock, its snapshot
// runs in the task's working copy beside the adoption, and the read answers success, which fails
// the row. The lock dropped from the adoption altogether (lockTaskCopy answering a release that
// does nothing, at once) fails it the same way.
func TestTheWorkspaceReadRefusesATasksWorkingCopyThatAnAdoptionHolds(t *testing.T) {
	useCommandBudget(t)
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	adopting, adopter := pod.shimAt(t, pod.issue, nil)
	c := newTaskCopy(t, pod, adopting, "legion/INFRA-1.d")
	c.run(t, "--ignore-working-copy", "metaedit", "--update-author", "-r", "@")
	c.write(t, map[string]string{"new.txt": "a file no jj command recorded\n"})
	release := filepath.Join(t.TempDir(), "release")
	// A row that fails before it lets the adoption go still lets it go, before its shims stop.
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
	log := c.recordJJ(t, "*' metaedit '*) while [ ! -e "+shellQuoted(release)+" ]; do sleep 0.01; done ;;\n")
	reading, reader := pod.shimAt(t, pod.issue, nil)

	adopting.send(t, shimwire.AdoptWorkingCopy{ID: "adopt", JJUser: adoptUser, JJEmail: adoptEmail, TimeoutMs: commandBudgetMillis(t), Branch: c.branch})
	testwait.Until(t, "the adoption to reach its metaedit", func() (string, bool) {
		data, _ := os.ReadFile(log)
		return string(data), strings.Contains(string(data), " metaedit ")
	})
	reading.send(t, shimwire.WorkspaceWork{ID: "read", Issue: "INFRA-1", TimeoutMs: commandBudgetMillis(t)})
	read, ok := reading.next(t).(shimwire.WorkspaceWorkResult)
	snapshot := "log -R " + c.dir + " -r @"
	snapshots := countLines(commandsRan(t, log), snapshot)
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, isAdoption := adopting.next(t).(shimwire.AdoptWorkingCopyResult)

	lock := c.dir + ".lock"
	if !ok || read.OK || !strings.Contains(read.Error, lock) {
		t.Errorf("the reading shim answered %#v while the adoption held the lock of the working copy %s, want a refusal naming its lock %s; log:\n%s", read, c.dir, lock, reader.log)
	}
	if snapshots != 0 {
		t.Errorf("the read ran its snapshot of the working copy %s (%q) %d time(s) while the adoption held its lock, want none; jj ran:\n%s",
			c.dir, snapshot, snapshots, strings.Join(commandsRan(t, log), "\n"))
	}
	if !isAdoption {
		t.Fatalf("the adopting shim answered %#v, want the adoption's result", got)
	}
	c.requireAdopted(t, got, adopter.log)
	if body, err := os.ReadFile(filepath.Join(c.dir, "new.txt")); err != nil || string(body) != "a file no jj command recorded\n" {
		t.Errorf("the edit on disk after the adoption is %q (%v), want it kept", body, err)
	}
}

// The identity of a second role of the task, whose adoption of the task's working copy overlaps
// the first's (TestTwoOverlappingAdoptionsOfATasksWorkingCopyTakeTurnsAndLoseNoEdit).
const (
	secondRoleUser  = "legion-reviewer[bot]"
	secondRoleEmail = "reviewer@example.test"
)

// Two adoptions of one task's working copy that overlap take turns, and lose no edit (cell 4).
// Every role of a task works that task's one working copy, so two roles' adoptions of it can
// overlap. A role left a changed tracked file and a new file on disk with no jj command after them,
// and another workspace of the clone rebased the task's working-copy commit, so jj reads the
// working copy stale. A first adoption holds the lock of the working copy, and a gated jj holds it
// at the freshness check's first read, before any update. A second role's adoption, sent then to
// another shim of the issue, writes the lock's wait line to its shim's log, naming the working
// copy, and runs no jj command. Let go, the first runs to its end, and every jj command of the
// second, its provision's first, runs after the first's last one: the recording jj logs each
// command with the email it runs under, the frame's identity for an adoption's own commands and
// the pod's user's for a provision's. Both answer success; each edit is held by a commit one of
// the answers names, or is still on disk as the role wrote it; and the role's next `jj status`
// finds the working copy fresh, with @ undescribed and authored by the second's identity.
//
// Its control is the lock dropped from the adoption (lockTaskCopy answering a release that does
// nothing, at once): the second then writes no wait line, and its provision's first command runs
// while the first is held, before the first's last command, which fails the row.
func TestTwoOverlappingAdoptionsOfATasksWorkingCopyTakeTurnsAndLoseNoEdit(t *testing.T) {
	useCommandBudget(t)
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	first, firstShim := pod.shimAt(t, pod.issue, nil)
	c := newTaskCopy(t, pod, first, "legion/INFRA-1.d")
	c.rewriteFromTheIssue(t)
	edits := map[string]string{"f.txt": "f, edited by a role\n", "new.txt": "a file no jj command recorded\n"}
	c.write(t, edits)
	scratch := t.TempDir()
	release, tagged := filepath.Join(scratch, "release"), filepath.Join(scratch, "tagged")
	// A row that fails before it lets the first adoption go still lets it go, before its shims stop.
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
	c.recordJJ(t, "*) printf '%s %s\\n' \"$JJ_EMAIL\" \"$*\" >> "+shellQuoted(tagged)+"\n"+
		"case \" $* \" in *' debug working-copy '*) while [ ! -e "+shellQuoted(release)+" ]; do sleep 0.01; done ;; esac ;;\n")
	second, secondShim := pod.shimAt(t, pod.issue, nil)
	// ran is each command the recording jj logged, its email first.
	ran := func() []string {
		data, err := os.ReadFile(tagged)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		var lines []string
		for line := range strings.Lines(string(data)) {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
		return lines
	}
	byFirst := func(line string) bool { return strings.HasPrefix(line, adoptEmail+" ") }
	waits := func() bool {
		for line := range strings.Lines(secondShim.log.String()) {
			if strings.Contains(line, "the adoption waits at most ") && strings.Contains(line, "Another holder keeps the lock of the working copy "+c.dir+":") {
				return true
			}
		}
		return false
	}

	first.send(t, shimwire.AdoptWorkingCopy{ID: "first", JJUser: adoptUser, JJEmail: adoptEmail, TimeoutMs: commandBudgetMillis(t), Branch: c.branch})
	held := 0
	testwait.Until(t, "the first adoption to reach its freshness check", func() ([]string, bool) {
		lines := ran()
		held = len(lines)
		return lines, slices.ContainsFunc(lines, func(line string) bool { return byFirst(line) && strings.Contains(line, " debug working-copy ") })
	})
	second.send(t, shimwire.AdoptWorkingCopy{ID: "second", JJUser: secondRoleUser, JJEmail: secondRoleEmail, TimeoutMs: commandBudgetMillis(t), Branch: c.branch})
	// Either the second is seen waiting for the lock, or it runs a jj command without it, which
	// ends the wait too, and the checks below fail.
	testwait.Until(t, "the second adoption to wait for the lock of the working copy, or to run a jj command", func() (string, bool) {
		return secondShim.log.String(), waits() || len(ran()) > held
	})
	waited := waits()
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	firstGot, isFirst := first.next(t).(shimwire.AdoptWorkingCopyResult)
	secondGot, isSecond := second.next(t).(shimwire.AdoptWorkingCopyResult)
	commands := ran()
	t.Logf("the first answered %+v and the second %+v; jj ran, each command after its email:\n%s", firstGot, secondGot, strings.Join(commands, "\n"))
	if !isFirst || !isSecond {
		t.Fatalf("the shims answered %#v and %#v, want the adoptions' results", firstGot, secondGot)
	}
	if !slices.ContainsFunc(commands, func(line string) bool { return strings.HasPrefix(line, secondRoleEmail+" ") }) {
		t.Fatalf("the recording jj logged no command under the second's email %s: the row cannot tell the adoptions' commands apart, its own premise", secondRoleEmail)
	}

	if !waited {
		t.Errorf("the second adoption's shim logged no wait for the lock of the working copy %s while the first adoption held it, want `the adoption waits at most <time>: Another holder keeps the lock of the working copy %s: …`; its log:\n%s", c.dir, c.dir, secondShim.log)
	}
	// Every line from held on that is not the first's is the second's: its provision's, under the
	// pod's user's email, and its own, under its frame's. The first line of the first's after the
	// second's first is an overlap.
	since := -1
	for i := held; i < len(commands); i++ {
		if !byFirst(commands[i]) {
			if since < 0 {
				since = i
			}
			continue
		}
		if since >= 0 {
			t.Errorf("the first adoption ran %q (line %d) after the second's first jj command %q (line %d), want every jj command of the second after the first's last", commands[i], i, commands[since], since)
			break
		}
	}

	if !firstGot.OK {
		t.Errorf("the first adoption of %s answered %#v, want success; log:\n%s", c.branch, firstGot, firstShim.log)
	}
	named := append(slices.Clone(firstGot.EditsCommits), secondGot.EditsCommits...)
	for name, body := range edits {
		onDisk, err := os.ReadFile(filepath.Join(c.dir, name))
		kept := err == nil && string(onDisk) == body
		for _, commit := range named {
			if in, err := c.try(t, "--ignore-working-copy", "file", "show", "-r", commit, "--", name); err == nil && strings.TrimSpace(in) == strings.TrimSpace(body) {
				kept = true
			}
		}
		if !kept {
			t.Errorf("the edit %s, %q, is neither on disk nor in a commit an answer names (%q): it is lost", name, body, named)
		}
	}
	c.requireAdoptedBy(t, secondGot, secondRoleEmail, secondShim.log)
}

// The adoption of a task's working copy that is there and fresh snapshots nothing. A role left an
// edit on disk that no jj command recorded. Every jj command the shim runs for the adoption, the
// provision's and the adoption's own, carries --ignore-working-copy, no `jj workspace update-stale`
// runs, the repository gains no snapshot of a working copy, the edit is still on disk, and the
// answer names no commit; the role's next `jj status` finds the working copy fresh, with @
// undescribed and authored by the frame's identity. The provision's commands reach the recording
// jj too: its read of the working copy's sparse patterns (workspace.CheckedOut) is in its log.
//
// Its control is the provision's update run on every working copy that is there, as for
// TestTheAdoptionOfAStaleTasksWorkingCopyNamesTheCommitThatHoldsItsEdits: the update then runs on
// the fresh working copy, without --ignore-working-copy, and snapshots the edit, which fails the
// row.
func TestTheAdoptionOfAFreshTasksWorkingCopyRunsNoUpdateStale(t *testing.T) {
	useCommandBudget(t)
	testbin.RequireJJFilters(t)
	pod := newTaskPod(t)
	p, shim := pod.shimAt(t, pod.issue, nil)
	c := newTaskCopy(t, pod, p, "legion/INFRA-1.d")
	const unrecorded, body = "unrecorded.txt", "an edit no jj command recorded\n"
	c.write(t, map[string]string{unrecorded: body})
	before := c.snapshots(t)
	log := c.recordJJ(t, "")

	got := pod.adopt(t, p, c.branch)
	ran := commandsRan(t, log)
	t.Logf("the shim answered %+v; jj ran:\n%s", got, strings.Join(ran, "\n"))
	if !got.OK || len(got.EditsCommits) != 0 {
		t.Fatalf("the adoption of %s answered %#v, want success naming no commit; log:\n%s", c.branch, got, shim.log)
	}
	if n := countLines(ran, " sparse list "); n != 1 {
		t.Fatalf("the provision's read of the sparse patterns ran %d time(s) through the recording jj, want once: the row is blind to the provision's commands", n)
	}
	if n := countLines(ran, "workspace update-stale"); n != 0 {
		t.Errorf("jj workspace update-stale ran %d time(s) on a fresh working copy, want none", n)
	}
	for _, command := range ran {
		if !strings.Contains(command, "--ignore-working-copy") {
			t.Errorf("the adoption ran jj %s without --ignore-working-copy", command)
		}
	}
	if after := c.snapshots(t); after != before {
		t.Errorf("the adoption snapshotted a working copy: %d snapshot operations before it, %d after", before, after)
	}
	if kept, err := os.ReadFile(filepath.Join(c.dir, unrecorded)); err != nil || string(kept) != body {
		t.Errorf("the edit on disk after the adoption is %q (%v), want it kept", kept, err)
	}
	c.requireAdopted(t, got, shim.log)
}
