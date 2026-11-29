package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// The working copy of a task of an issue's plan is a jj workspace of the clone the issue's own
// working copy is a workspace of, beside it, on the task's branch as origin has it: a first give
// of a slug and a later give of one alike.
func TestATasksWorkingCopyIsAWorkspaceOfTheIssuesClone(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	for _, task := range []struct{ branch, dir, file string }{
		{branch: "legion/WIDGETS-42.d", dir: "widgets-42.d", file: "d.txt"},
		{branch: "legion/WIDGETS-42.b.2", dir: "widgets-42.b.2", file: "b.txt"},
	} {
		head := pushRemoteBranch(t, run.remote, task.branch, task.file)
		working, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, task.branch, req.Log)
		if err != nil {
			t.Fatalf("ProvisionTask(%s): %v", task.branch, err)
		}
		if want := filepath.Join(filepath.Dir(issue.Dir), task.dir); working.Dir != want {
			t.Errorf("the working copy of %s is at %s, want %s beside the issue's", task.branch, working.Dir, want)
		}
		if working.Clone != issue.Clone || working.Bookmark != task.branch {
			t.Errorf("the working copy of %s is a workspace of %s on %s, want of the issue's clone %s on its branch", task.branch, working.Clone, working.Bookmark, issue.Clone)
		}
		if parent := commitOf(t, working.Dir, "@-"); parent != head {
			t.Errorf("the working copy of %s starts at %s, want origin's head of the branch %s", task.branch, parent, head)
		}
		if _, err := os.Stat(filepath.Join(working.Dir, task.file)); err != nil {
			t.Errorf("the working copy of %s holds no checkout of its branch: %v", task.branch, err)
		}
	}
	listed := runSetup(t, issue.Clone, "jj", "workspace", "list", "--ignore-working-copy", "--color=never", "-R", issue.Clone)
	var names []string
	for _, line := range OutputLines(listed) {
		name, _, _ := strings.Cut(line, ":")
		names = append(names, name)
	}
	for _, want := range []string{"widgets-42", "widgets-42.d", "widgets-42.b.2"} {
		if !slices.Contains(names, want) {
			t.Errorf("the clone's workspaces are %q, want %s among them", names, want)
		}
	}
	if parent, main := commitOf(t, issue.Dir, "@-"), commitOf(t, issue.Clone, "main@origin"); parent != main {
		t.Errorf("the issue's own working copy moved to %s, want it on main's %s", parent, main)
	}
}

// A task's branch that origin does not have makes no working copy: the branch is on GitHub from
// the task's start, so its absence is refused by name, and no workspace starts at the default
// branch in its place.
func TestATasksBranchThatOriginLacksMakesNoWorkingCopy(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	_, err = ProvisionTask(context.Background(), context.Background(), run, issue.Dir, "legion/WIDGETS-42.e", req.Log)
	if err == nil || !strings.Contains(err.Error(), "legion/WIDGETS-42.e") {
		t.Fatalf("ProvisionTask of a branch origin lacks = %v, want a refusal naming the branch", err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.e")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused working copy's directory = %v, want none", statErr)
	}
}

// The wait for the clone's lock ends with its caller's context: a provision of a task's working
// copy while another holder keeps the clone's lock (CloneLock) is refused once its context ends,
// naming the lock it waited for and the context's reason, and makes nothing; the holder keeps the
// lock. The answer is waited for with no span of its own (testwait.Receive), so a wait that never
// reads its context fails the row by name at the test binary's deadline.
func TestTheWaitForTheClonesLockEndsWithItsContext(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	holder := CloneLock(issue.Clone)
	holder.Lock()
	t.Cleanup(holder.Unlock)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		_, err := ProvisionTask(ctx, context.Background(), run, issue.Dir, branch, req.Log)
		answer <- err
	}()
	err = testwait.Receive(t, "ProvisionTask's answer once its context ended", answer)
	lock := filepath.Join(issue.Clone, ".git")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "wait for the lock of the shared clone, a flock of "+lock) {
		t.Fatalf("ProvisionTask while another holder keeps the clone's lock = %v, want the wait for the lock of %s refused with its context's deadline", err, lock)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused working copy's directory = %v, want none", statErr)
	}
	if other := CloneLock(issue.Clone); other.TryLock() {
		other.Unlock()
		t.Errorf("the clone's lock was free after the refused wait, while its holder keeps it")
	}
}

// lostTask is an issue whose task's working copy was made on its branch, which origin has at head,
// and then lost, as a volume that went loses it: forgotten, its directory gone, the shared clone
// and its bookmark of the branch kept.
type lostTask struct {
	run         *recordingRunner
	req         Request
	issue, head string
	task        Workspace
}

func taskThenLost(t *testing.T, branch string) lostTask {
	t.Helper()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	head := pushRemoteBranch(t, run.remote, branch, "task.txt")
	task, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	runSetup(t, task.Clone, "jj", "workspace", "forget", filepath.Base(task.Dir), "-R", task.Clone)
	if err := os.RemoveAll(task.Dir); err != nil {
		t.Fatal(err)
	}
	return lostTask{run: run, req: req, issue: issue.Dir, head: head, task: task}
}

// moveTaskBookmark moves the bookmark of l's task in the shared clone onto a new commit on top of
// it, described as description ("" for none), as a move never pushed does, and returns the commit.
func (l lostTask) moveTaskBookmark(t *testing.T, description string) string {
	t.Helper()
	runSetup(t, l.task.Clone, "jj", "new", "--no-edit", jjString(l.task.Bookmark), "-m", description, "--ignore-working-copy")
	runSetup(t, l.task.Clone, "jj", "bookmark", "set", l.task.Bookmark, "-r", jjString(l.task.Bookmark)+"+", "--ignore-working-copy")
	return commitOf(t, l.task.Clone, jjString(l.task.Bookmark))
}

// A task's working copy names no default branch, and GitHub holds its branch and the task's
// commits from the task's start (ProvisionTask). So each refusal of a task's bookmark that names
// ways out names only those that keep that branch, never a start from a default branch nor a
// deletion of the branch on GitHub, which would delete the task's commits and leave a branch
// neither the clone nor origin has: a deletion in the shared clone never pushed is restored or
// cancelled, and a conflict keeps an added commit, also where an issue's working copy would set an
// undescribed move aside and start at its default branch. Each refusal is read whole, and the
// provision registers nothing.
func TestATasksBookmarkIsRefusedWithTheWaysOutThatKeepItsBranch(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"
	for _, tc := range []struct {
		name string
		// leave puts the bookmark of branch, tracked at l.head in the shared clone, in the row's
		// state, and returns the refusal ProvisionTask must answer with.
		leave func(t *testing.T, l lostTask) string
	}{
		{"deleted in the shared clone and never pushed", func(t *testing.T, l lostTask) string {
			runSetup(t, l.task.Clone, "jj", "bookmark", "delete", branch, "--ignore-working-copy")
			return "Bookmark " + branch + " was deleted in the shared clone " + l.task.Clone + " and the deletion never pushed, while " + branch + "@origin is tracked at " +
				l.head + "; workspace " + l.task.Dir + " was not created. Restore it: " + wayOut(l.task.Clone, "bookmark", "set", jjString(branch), "-r", originRow(branch)) +
				". Cancel the deletion, and the next provisioning adopts origin's branch: " + wayOut(l.task.Clone, "bookmark", "forget", exactName(branch))
		}},
		{"moved in the shared clone while origin moved", func(t *testing.T, l lostTask) string {
			local := l.moveTaskBookmark(t, "never pushed")
			moved := pushRemoteBranch(t, l.run.remote, branch, "moved.txt")
			return "Bookmark " + branch + " is conflicted (adds " + local + ", " + moved + "; removes " + l.head + "); workspace " + l.task.Dir +
				" was not created. Keep one of its added commits: " + wayOut(l.task.Clone, "bookmark", "set", jjString(branch), "-r", "<commit>")
		}},
		{"moved onto an undescribed commit, then deleted on GitHub", func(t *testing.T, l lostTask) string {
			local := l.moveTaskBookmark(t, "")
			runSetup(t, l.req.StateDir, "git", "--git-dir="+l.run.remote, "update-ref", "-d", "refs/heads/"+branch)
			return "Bookmark " + branch + " is conflicted (adds " + local + "; removes " + l.head + "), one side a deletion; workspace " + l.task.Dir +
				" was not created. Keep its added commit: " + wayOut(l.task.Clone, "bookmark", "set", jjString(branch), "-r", local)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := taskThenLost(t, branch)
			want := tc.leave(t, l)
			before := len(l.run.Calls())
			_, err := ProvisionTask(context.Background(), context.Background(), l.run, l.issue, branch, l.req.Log)
			if err == nil || err.Error() != want {
				t.Fatalf("ProvisionTask of the task's bookmark %s = %v,\nwant %q", tc.name, err, want)
			}
			nothingProvisioned(t, l.run, before, l.task, "the refusal", "jj", "bookmark", "track")
		})
	}
}

// The directory of a task's working copy is the issue's own for the issue's branch, and the
// directory beside it named for the branch otherwise; a branch of no task of that issue has none.
func TestTaskDirIsBesideTheIssuesWorkspace(t *testing.T) {
	t.Parallel()
	issue, err := Location(filepath.Join(t.TempDir(), "state"), ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	beside := filepath.Dir(issue.Dir)
	for branch, want := range map[string]string{
		"":                       issue.Dir,
		"legion/WIDGETS-42":      issue.Dir,
		"legion/WIDGETS-42.d":    filepath.Join(beside, "widgets-42.d"),
		"legion/WIDGETS-42.b.2":  filepath.Join(beside, "widgets-42.b.2"),
		"legion/WIDGETS-42.t-0a": filepath.Join(beside, "widgets-42.t-0a"),
	} {
		got, err := TaskDir(issue.Dir, branch)
		if err != nil || got != want {
			t.Errorf("TaskDir(%q) = %q, %v; want %q", branch, got, err, want)
		}
	}
	for _, branch := range []string{
		"main",
		"legion/WIDGETS-43.d",
		"legion/WIDGETS-42.d/../x",
		"legion/WIDGETS-42.D",
		"legion/WIDGETS-42.removing",
	} {
		if got, err := TaskDir(issue.Dir, branch); err == nil {
			t.Errorf("TaskDir(%q) = %q, want a refusal", branch, got)
		}
	}
	if got, err := TaskDir(filepath.Join(t.TempDir(), "elsewhere"), "legion/WIDGETS-42.d"); err == nil {
		t.Errorf("TaskDir of a directory that is no issue's working copy = %q, want a refusal", got)
	}
	for branch, want := range map[string]string{"legion/WIDGETS-42": "WIDGETS-42", "legion/WIDGETS-42.d": "WIDGETS-42.d", "legion/WIDGETS-42.b.2": "WIDGETS-42.b.2"} {
		if got, err := Name(branch); err != nil || got != want {
			t.Errorf("Name(%q) = %q, %v; want %q", branch, got, err, want)
		}
	}
	for _, branch := range []string{"", "main", "legion/WIDGETS-42.d/../x"} {
		if got, err := Name(branch); err == nil {
			t.Errorf("Name(%q) = %q, want a refusal", branch, got)
		}
	}
}

// The variables TestHelperProvision reads: which of the two processes it is, and what it works on.
// Each begins LEGION_TEST_, which the package's TestMain leaves to a child (fixtureenv.Guard).
const (
	helperRoleEnv    = "LEGION_TEST_TASK_COPY_ROLE"
	helperHomeEnv    = "LEGION_TEST_TASK_COPY_HOME"
	helperLogEnv     = "LEGION_TEST_TASK_COPY_LOG"
	helperReleaseEnv = "LEGION_TEST_TASK_COPY_RELEASE"
	helperIssueEnv   = "LEGION_TEST_TASK_COPY_ISSUE"
	helperBranchEnv  = "LEGION_TEST_TASK_COPY_BRANCH"
)

// Two processes that add a working copy to one clone take turns: a process that holds the clone's
// lock (CloneLock), as a pane's shim or the daemon does for the length of what it adds, keeps a
// second process's ProvisionTask of the same clone from running git or jj until it lets go. The
// line ProvisionTask logs before it waits shows only that the second found the lock held: its wait
// (CloneLocker.LockContext) tries the lock again at each tick and so never waits in the kernel. So
// the second runs git and jj through wrappers that log each run, and the row reads the turns from
// that log. A second that runs git or jj while the first holds the lock fails the row; the first
// holds it for 2 s after the second logs its wait, so a second that skips the lock but runs nothing
// for 2 s is not caught, and a second that waits is never failed. Once both have ended, the row
// holds the lines they logged to the order of the turns, the second's first run of git or jj to a
// place after the first let go, and the second's working copy to being there.
func TestTwoProvisionsOfOneCloneTakeTurns(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	pushRemoteBranch(t, run.remote, "legion/WIDGETS-42.d", "d.txt")
	scratch := t.TempDir()
	log, release := filepath.Join(scratch, "log"), filepath.Join(scratch, "release")
	helper := func(role string) *exec.Cmd {
		command := exec.Command(os.Args[0], "-test.run=^TestHelperProvision$", "-test.count=1")
		command.Env = append(os.Environ(), helperRoleEnv+"="+role, helperHomeEnv+"="+os.Getenv("HOME"), helperLogEnv+"="+log,
			helperReleaseEnv+"="+release, helperIssueEnv+"="+issue.Dir, helperBranchEnv+"=legion/WIDGETS-42.d")
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		return command
	}

	// A failure on the way still lets the holder go, so neither process outlives the row.
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	first := helper("hold")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	waitForLog(t, log, "the first holding the lock", func(lines []string) bool { return slices.Contains(lines, "first holds") })
	second := helper("provision")
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	// Either the second is seen waiting for the lock, or it went on without one: the line it writes
	// once it has ended, its working copy there or not, ends the wait too, and the order below
	// fails.
	waitForLog(t, log, "the second waiting for the lock or ended", func(lines []string) bool {
		return slices.ContainsFunc(lines, func(line string) bool {
			return line == "second waits" || line == "second added" || strings.HasPrefix(line, "second failed")
		})
	})
	// The line the second logs is written before its wait, so it shows the second found the lock
	// held, not that it waits. The second runs git and jj through wrappers that log each run, and it
	// runs neither before it holds the lock: a run of either while the first still holds the lock is
	// a second that went on without waiting. It is watched for a while before the first lets go.
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		written, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if lines := OutputLines(string(written)); slices.ContainsFunc(lines, isToolRun) {
			t.Errorf("the second ran git or jj while the first held the clone's lock: %q", lines)
			break
		}
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		t.Errorf("the process that held the lock: %v", err)
	}
	if err := second.Wait(); err != nil {
		t.Errorf("the process that provisioned: %v", err)
	}
	written, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := OutputLines(string(written))
	if got, want := slices.DeleteFunc(slices.Clone(lines), isToolRun), []string{"first holds", "second asks", "second waits", "first lets go", "second added"}; !slices.Equal(got, want) {
		t.Errorf("the two processes logged %q, want %q: the second added its working copy while the first held the clone's lock", got, want)
	}
	if ran, let := slices.IndexFunc(lines, isToolRun), slices.Index(lines, "first lets go"); ran < 0 || ran < let {
		t.Errorf("the second's first run of git or jj is line %d of %q, want one after the first let go (line %d)", ran, lines, let)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")); err != nil {
		t.Errorf("the second's working copy: %v", err)
	}
}

// A provision of a task's working copy lets the clone's lock go before any command that takes the
// working copy's own lock, which jj holds while a command writes the working copy: a checkout of
// the working copy that another adoption started holds it for as long as CheckoutTimeout. The
// first process holds that lock, as jj 0.46 takes it (TestHelperProvision's "hold-working-copy"),
// and a second process's ProvisionTask of the working copy, which is there and checked out, runs
// `jj workspace update-stale`, which waits for it. The second's jj wrapper logs each run before jj
// starts, so once that line is in the log the test asks for the clone's lock (CloneLock), and must
// get it within 5 s, while the first still holds the working copy's lock; the first then lets go,
// and the second ends after it, with the working copy whole. The second ending only after the first
// lets go is what shows that its jj waited for the lock the first held.
//
// A provision that holds the clone's lock while update-stale waits fails the row: the test's wait
// for the lock ends at its 5 s, since the first lets go only after it. So does one that runs no
// update-stale, or whose earlier command waits for the working copy's lock, since update-stale is
// then not logged before the first lets go: the second's end, or testwait's bound, ends that wait.
// The row reads the clone's lock while update-stale waits, and at no other time: a provision that
// takes the clone's lock again after update-stale, or holds it across a checkout, which this
// working copy, checked out already, does not run, is not caught.
func TestAProvisionLetsTheClonesLockGoBeforeItWaitsForTheWorkingCopysLock(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "d.txt")
	task, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	scratch := t.TempDir()
	log, release := filepath.Join(scratch, "log"), filepath.Join(scratch, "release")
	helper := func(role string) *exec.Cmd {
		command := exec.Command(os.Args[0], "-test.run=^TestHelperProvision$", "-test.count=1")
		command.Env = append(os.Environ(), helperRoleEnv+"="+role, helperHomeEnv+"="+os.Getenv("HOME"), helperLogEnv+"="+log,
			helperReleaseEnv+"="+release, helperIssueEnv+"="+issue.Dir, helperBranchEnv+"="+branch)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		return command
	}

	// A failure on the way still lets the holder go, so neither process outlives the row.
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	first := helper("hold-working-copy")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	waitForLog(t, log, "the first holding the working copy's lock", func(lines []string) bool { return slices.Contains(lines, "first holds") })
	second := helper("provision")
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	// Either the second runs update-stale, or it ended without: the line it writes once it has
	// ended ends the wait too, and the order below fails.
	waitForLog(t, log, "the second running jj workspace update-stale or ended", func(lines []string) bool {
		return slices.ContainsFunc(lines, func(line string) bool {
			return isUpdateStale(line) || line == "second added" || strings.HasPrefix(line, "second failed")
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clone := CloneLock(task.Clone)
	if err := clone.LockContext(ctx); err != nil {
		t.Errorf("the clone's lock while the second's update-stale waits for the working copy's lock: %v, want it free", err)
	} else {
		appendLine(t, log, "the test holds the clone's lock")
		clone.Unlock()
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		t.Errorf("the process that held the working copy's lock: %v", err)
	}
	if err := second.Wait(); err != nil {
		t.Errorf("the process that provisioned: %v", err)
	}
	written, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := OutputLines(string(written))
	if got, want := slices.DeleteFunc(slices.Clone(lines), isToolRun), []string{"first holds", "second asks", "the test holds the clone's lock", "first lets go", "second added"}; !slices.Equal(got, want) {
		t.Errorf("the two processes and the test logged %q, want %q: the test takes the clone's lock while the first holds the working copy's, and the second ends after the first lets go", got, want)
	}
	if stale, held := slices.IndexFunc(lines, isUpdateStale), slices.Index(lines, "the test holds the clone's lock"); stale < 0 || held < stale {
		t.Errorf("the second's update-stale is line %d of %q, want one before the test held the clone's lock (line %d)", stale, lines, held)
	}
	if _, err := os.Stat(filepath.Join(task.Dir, "d.txt")); err != nil {
		t.Errorf("the working copy after the second's provision holds no checkout of its branch: %v", err)
	}
	if whole, err := CheckedOut(context.Background(), run, task); err != nil || !whole {
		t.Errorf("CheckedOut of the working copy after the second's provision = %t, %v, want true", whole, err)
	}
}

// TestHelperProvision is the child process of TestTwoProvisionsOfOneCloneTakeTurns and
// TestAProvisionLetsTheClonesLockGoBeforeItWaitsForTheWorkingCopysLock: "hold" takes the clone's
// lock, and "hold-working-copy" the lock jj takes of the task's working copy, and each keeps it
// until the release file is there; "provision" adds the task's working copy, or brings the one
// there up to date, with ProvisionTask, through a git and a jj that log each run with its
// arguments. Run any other way, it does nothing.
func TestHelperProvision(t *testing.T) {
	// Not parallel: as a child of a test of two processes it sets that child's home and jj identity with t.Setenv.
	role := os.Getenv(helperRoleEnv)
	if role == "" {
		t.Skip("the child process of TestTwoProvisionsOfOneCloneTakeTurns and TestAProvisionLetsTheClonesLockGoBeforeItWaitsForTheWorkingCopysLock")
	}
	for _, entry := range fixtureenv.Home(os.Getenv(helperHomeEnv)) {
		key, value, _ := strings.Cut(entry, "=")
		t.Setenv(key, value)
	}
	t.Setenv("JJ_USER", "Legion test")
	t.Setenv("JJ_EMAIL", "legion-test@example.invalid")
	log := os.Getenv(helperLogEnv)
	issue, branch := os.Getenv(helperIssueEnv), os.Getenv(helperBranchEnv)
	clone, err := locationOf(issue)
	if err != nil {
		t.Fatal(err)
	}
	switch role {
	case "hold":
		lock := CloneLock(clone.Clone)
		lock.Lock()
		holdUntilReleased(t, log, lock.Unlock)
	case "hold-working-copy":
		// jj 0.46 takes a working copy's lock as an exclusive flock of this file, which it creates
		// and removes when it lets go: in a scratch repository, `jj workspace update-stale`, `jj
		// sparse reset` and `jj status` each waited on a flock of it held from outside jj, and a jj
		// command run with --ignore-working-copy did not.
		dir, err := TaskDir(issue, branch)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(filepath.Join(dir, ".jj", "working_copy", "working_copy.lock"), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		holdUntilReleased(t, log, func() { _ = file.Close() })
	case "provision":
		appendLine(t, log, "second asks")
		logged := func(line string) {
			t.Log(line)
			if strings.HasSuffix(line, "waits for its lock") {
				appendLine(t, log, "second waits")
			}
		}
		tools := testTools(t)
		for name, path := range tools {
			wrapper := filepath.Join(t.TempDir(), name)
			script := "#!/bin/sh\nprintf 'second runs %s %s\\n' '" + name + "' \"$*\" >> '" + log + "'\nexec '" + path + "' \"$@\"\n"
			if err := execfile.Write(wrapper, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			tools[name] = wrapper
		}
		if _, err := ProvisionTask(context.Background(), context.Background(), NewRunner(procgroup.NoReaper, testTimeout, tools), issue, branch, logged); err != nil {
			appendLine(t, log, "second failed: "+err.Error())
			t.Fatalf("ProvisionTask: %v", err)
		}
		appendLine(t, log, "second added")
	default:
		t.Fatalf("no helper role %q", role)
	}
}

// holdUntilReleased logs that the first holds its lock, keeps it until the release file is there,
// then logs that it lets go and lets the lock go with letGo.
func holdUntilReleased(t *testing.T, log string, letGo func()) {
	t.Helper()
	appendLine(t, log, "first holds")
	deadline := time.Now().Add(5 * time.Minute)
	for {
		if _, err := os.Stat(os.Getenv(helperReleaseEnv)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no release came")
		}
		time.Sleep(10 * time.Millisecond)
	}
	appendLine(t, log, "first lets go")
	letGo()
}

// isToolRun says whether line is one the second's git or jj wrapper logged at a run of it: the
// tool's name and its arguments after "second runs ".
func isToolRun(line string) bool { return strings.HasPrefix(line, "second runs ") }

// isUpdateStale says whether line is the second's jj wrapper's log of a run of `jj workspace
// update-stale`.
func isUpdateStale(line string) bool {
	return strings.HasPrefix(line, "second runs jj ") && strings.Contains(line, " workspace update-stale ")
}

// appendLine appends line to the log a row and its processes share; each write is one append, so
// the file holds the lines in the order they were written.
func appendLine(t *testing.T, log, line string) {
	t.Helper()
	file, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

// waitForLog waits until done answers true of the lines log holds, as long as testwait's bound
// lets a wait last; what names what it waits for, and a failure shows the lines last read.
func waitForLog(t *testing.T, log, what string, done func(lines []string) bool) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		written, err := os.ReadFile(log)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		lines := OutputLines(string(written))
		return lines, done(lines)
	})
}
