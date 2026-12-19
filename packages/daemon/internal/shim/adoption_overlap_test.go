package shim_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The two operation times an overlap's operations carry (JJ_OP_TIMESTAMP). The next jj command
// that loads the repository merges two operations that ran beside each other in the order of
// their times, and that order decides which commit of @'s change the merge leaves at @: the
// change's, whose tree the working copy did not record, or the snapshot's, which carries the
// author @ had (jj 0.46.0-sami.20261127-111037).
const earlierOperation, laterOperation = "2001-02-03T04:05:06+00:00", "2001-02-03T04:05:07+00:00"

// overlapOrder is the time each of an overlap's two operations carries.
type overlapOrder struct{ snapshot, change string }

var (
	snapshotFirst = overlapOrder{snapshot: earlierOperation, change: laterOperation}
	changeFirst   = overlapOrder{snapshot: laterOperation, change: earlierOperation}
)

// overlapEdits are the edits a role leaves on disk with no jj command between them and the
// adoption: a changed tracked file and a new one.
var overlapEdits = map[string]string{"README.md": "smoke, edited by a role\n", "new.txt": "a file no jj command recorded\n"}

// overlappedChange is the case of a recording jj in which a jj command that snapshots the
// workspace overlaps the adoption's change, its metaedit or its `jj new`, as the daemon's
// workspace read could before the workspace lock and a role's background job still can. The first
// time the change runs, the real jj snapshots the workspace (`jj status`, under the previous role's
// identity), taking in the edits on disk that no jj command recorded, then runs between, shell of
// the caller's ("" for none), and then runs the change at the operation before that snapshot
// (--at-op), as a change that loaded the repository before the snapshot committed does: the two
// commit operations beside each other, each with the time order gives it. marker is a file of the
// test's own; the adoption's later rounds run the real jj alone.
func overlappedChange(marker string, order overlapOrder, between string) string {
	return "*' metaedit '*|*' new '*)\nif [ ! -e " + shellQuoted(marker) + " ]; then\n: > " + shellQuoted(marker) + "\n" +
		"before=$(\"$REAL\" --ignore-working-copy op log -n1 --no-graph -T id) || exit 9\n" +
		"JJ_USER=implementer JJ_EMAIL=implementer@example.test JJ_OP_TIMESTAMP=" + order.snapshot + " \"$REAL\" status >/dev/null 2>&1 || exit 9\n" +
		between +
		"JJ_OP_TIMESTAMP=" + order.change + " exec \"$REAL\" --at-op \"$before\" \"$@\"\nfi ;;\n"
}

// pauseForTheLock is the shell an overlappedChange runs between its snapshot and its change for a
// test that takes jj's working-copy lock there: it writes snapshotted, the snapshot having ended
// and let the lock go, and waits until the test has written held, so the change runs and ends
// with the test holding the lock.
func pauseForTheLock(snapshotted, held string) string {
	return ": > " + shellQuoted(snapshotted) + "\nwhile [ ! -e " + shellQuoted(held) + " ]; do sleep 0.01; done\n"
}

// fileIn is what revision holds at name, read without a snapshot, and whether it holds the file.
func (w podWorkspace) fileIn(revision, name string) (string, bool) {
	w.t.Helper()
	out, err := w.runner("tester").Try(w.dir, w.jj, "--ignore-working-copy", "file", "show", "-r", revision, "--", name)
	return strings.TrimSpace(out), err == nil
}

// requireAdopted holds after an adoption that answered got:
// the role's next ordinary `jj status` exits 0 and reports no stale working copy; @ is undescribed
// and authored by the adoption's identity, tester; and each of edits is in @ and on disk, or in a
// commit the answer names. log is the shim's log.
func (w podWorkspace) requireAdopted(got shimwire.AdoptWorkingCopyResult, log *syncBuffer, edits map[string]string) {
	w.t.Helper()
	w.t.Logf("the shim answered %+v; its log:\n%s", got, log)
	if !got.OK {
		w.t.Fatalf("the shim answered %#v, want a successful adoption; log:\n%s", got, log)
	}
	status, err := w.try("tester", "jj", "status")
	if err != nil || strings.Contains(strings.ToLower(status), "stale") {
		w.t.Errorf("jj status after the adoption ended %v and printed:\n%s\nwant exit 0 and no stale working copy", err, status)
	}
	if at := w.as("tester", "jj", "--ignore-working-copy", "log", "-r", "@", "--no-graph", "-T", `description ++ "|" ++ author.name() ++ " " ++ author.email()`); at != "|tester tester@example.test" {
		w.t.Errorf("@ after the adoption is %q (description|author), want an undescribed commit authored by tester tester@example.test", at)
	}
	for name, body := range edits {
		inAt, _ := w.fileIn("@", name)
		onDisk, _ := os.ReadFile(filepath.Join(w.dir, name))
		if inAt == strings.TrimSpace(body) && string(onDisk) == body {
			continue
		}
		if !slices.ContainsFunc(got.EditsCommits, func(commit string) bool {
			held, ok := w.fileIn(commit, name)
			return ok && held == strings.TrimSpace(body)
		}) {
			w.t.Errorf("the edit of %s is neither in @ and on disk (@ holds %q, the disk %q) nor in a commit the answer names (%q); log:\n%s",
				name, inAt, onDisk, got.EditsCommits, log)
		}
	}
}

// merged is whether the repository's operation log holds a merge of two operations that ran
// beside each other: the mark that an overlap was made.
func (w podWorkspace) merged() bool {
	w.t.Helper()
	ops := w.as("tester", "jj", "--ignore-working-copy", "op", "log", "--no-graph", "-T", `description ++ "\n"`, "--color=never")
	return strings.Contains(ops, "reconcile divergent operations")
}

// requireGitHeadAtParent holds that git's HEAD in the workspace, which shares its tree with git,
// names @'s parent, as the adoption leaves it (after `jj new` the
// new working-copy commit is one whose parent git's HEAD names).
func (w podWorkspace) requireGitHeadAtParent() {
	w.t.Helper()
	head := w.as("tester", "git", "rev-parse", "HEAD")
	if parent := w.as("tester", "jj", "--ignore-working-copy", "log", "-r", "@-", "--no-graph", "-T", "commit_id"); head != parent {
		w.t.Errorf("git's HEAD after the adoption is %s, want @'s parent %s", head, parent)
	}
}

// A jj command that snapshots the workspace while the adoption runs breaks nothing that
// requireAdopted holds. The adoption's commands take no working-copy lock of jj's, so a snapshot
// that loaded the repository before the adoption's change commits its operation beside the
// change's, and the next load merges the two: @'s change is divergent, and @ is the change's
// commit, whose tree the working copy did not record, or the snapshot's, which carries the
// previous role's author; on the `jj new` branch @ is the described commit again or the new
// commit on the snapshot's, with git's HEAD left on the described commit as it was before the
// snapshot. On each branch and in each merge order the adoption answers success, git's HEAD names
// @'s parent, the role's next `jj status` finds the working copy fresh, @ is undescribed and
// authored by the adoption's identity, and each edit is in @ and on disk or in a commit the answer
// names. So it is where an earlier overlap left the working copy stale with the edits already
// committed in a divergent commit of @'s change: the update has nothing to snapshot, and the
// answer names that commit (bringUpToDate).
//
// The jj is the pinned one (fixturegit.PinnedJJ), run by a recording wrapper that also makes the
// overlap, with operation times that fix the merge's order.
func TestAnAdoptionOverlappedByASnapshotOfItsWorkspaceLeavesItFreshAndLosesNoEdit(t *testing.T) {
	useCommandBudget(t)
	jj := fixturegit.PinnedJJ(t)
	overlapping := func(order overlapOrder) func(podWorkspace, string) string {
		return func(_ podWorkspace, marker string) string { return overlappedChange(marker, order, "") }
	}
	for _, tc := range []struct {
		name string
		// described is whether the previous role left @ described, so the adoption runs `jj new`.
		described bool
		// arrange answers the cases of the shim's recording jj, once the edits are on disk; marker
		// is a file of the test's own a case may use.
		arrange func(w podWorkspace, marker string) string
		// named is whether the answer must name the commit that holds the edits.
		named bool
	}{
		{name: "metaedit, the snapshot's operation merged first", arrange: overlapping(snapshotFirst)},
		{name: "metaedit, the change's operation merged first", arrange: overlapping(changeFirst), named: true},
		{name: "jj new, the snapshot's operation merged first", described: true, arrange: overlapping(snapshotFirst)},
		{name: "jj new, the change's operation merged first", described: true, arrange: overlapping(changeFirst)},
		{name: "the edits already in a divergent commit before the update", named: true,
			arrange: func(w podWorkspace, _ string) string {
				// Another role's metaedit loaded the repository before a snapshot and committed
				// after it, merged first: @ is that metaedit's commit, and the snapshot's commit,
				// which holds the edits, is the other commit of @'s change.
				before := w.as("tester", "jj", "--ignore-working-copy", "op", "log", "-n1", "--no-graph", "-T", "id")
				w.runner("implementer").With("JJ_OP_TIMESTAMP="+laterOperation).Run(w.dir, w.jj, "status")
				w.runner("reviewer").With("JJ_OP_TIMESTAMP="+earlierOperation).
					Run(w.dir, w.jj, "--ignore-working-copy", "--at-op", before, "metaedit", "--update-author", "-r", "@")
				if status, err := w.try("tester", "jj", "status"); err == nil || !strings.Contains(status, "The working copy is stale") {
					w.t.Fatalf("jj status after the overlap ended %v and printed:\n%s\nwant the stale working copy every ordinary command meets", err, status)
				}
				return ""
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPodWorkspace(t, jj)
			w.as("implementer", "jj", "metaedit", "--update-author")
			if tc.described {
				w.write(map[string]string{"previous.txt": "the previous role's work\n"})
				w.as("implementer", "jj", "describe", "-m", "feat: the previous role's change")
			}
			w.write(overlapEdits)
			bin, _ := recordingJJ(t, jj, tc.arrange(w, filepath.Join(t.TempDir(), "overlapped")))

			got, shim := w.adoptWith("tester", bin, commandBudgetMillis(t))
			if !w.merged() {
				t.Fatalf("the repository's operation log holds no merge of two operations: the overlap was not made; log:\n%s", shim.log)
			}
			if got.OK {
				w.requireGitHeadAtParent()
			}
			w.requireAdopted(got, shim.log, overlapEdits)
			if tc.named && len(got.EditsCommits) == 0 {
				t.Errorf("the answer names no commit, want the one that holds the edits; log:\n%s", shim.log)
			}
			for _, commit := range got.EditsCommits {
				if shim.log.count(commit) != 1 {
					t.Errorf("the shim's log does not name %s, which the answer names:\n%s", commit, shim.log)
				}
			}
		})
	}
}

// The adoption waits for a snapshot that holds jj's working-copy lock, so the snapshot commits
// first. In an issue pod's workspace the test holds that lock, the file the adoption waits on
// (shim.WorkingCopyLock), as a jj command that snapshots the workspace does, and lets it go only
// once the shim has logged that the adoption waits for it, so the adoption finds it held where
// each case says: a real snapshot holds it only as long as its snapshot takes, which a loaded
// machine can spend before the adoption gets there.
//
// Held when the adoption starts, behind a `jj status` that recorded the edits and ended: the case
// first proves that a real jj blocks on the file the adoption waits on (requireJJWaitsFor), so the
// file the test holds is the lock jj takes. The adoption then waits before its first jj command,
// says so in one line of the shim's log, loads the repository after the snapshot, and runs every
// command with --ignore-working-copy and no `jj workspace update-stale`.
//
// Held at the check after the change: the recording jj runs a real snapshot to its end and then
// the adoption's metaedit at the operation before it, so the two commit operations beside each
// other (overlappedChange), and the test takes the lock between the two, as a snapshot that loaded
// the repository before the change still holds it after the change. The snapshot has let go of
// each lock it took, git's among them, before the change starts, so the pod's workspace serves.
// The adoption waits before the check after its change and says so in one line while its change
// is still the last jj command it ran; only then does the check read the working copy (`jj debug
// working-copy`), and it reads the snapshot's operation, merged with the change's in either order.
//
// Either way R1 and R4 hold, as
// TestAnAdoptionOverlappedByASnapshotOfItsWorkspaceLeavesItFreshAndLosesNoEdit holds them.
func TestTheAdoptionWaitsForASnapshotThatHoldsJJsWorkingCopyLock(t *testing.T) {
	useCommandBudget(t)
	jj := fixturegit.PinnedJJ(t)
	for _, tc := range []struct {
		name string
		// atTheCheck is whether the test holds jj's working-copy lock at the check after the
		// adoption's change, behind a snapshot beside the change with order its operation's time
		// and the change's, rather than when the adoption starts.
		atTheCheck bool
		order      overlapOrder
		// when is where the shim's line says the adoption waited.
		when string
	}{
		{name: "held when the adoption starts", when: "before its first jj command"},
		{name: "held at the check after the change, the snapshot's operation merged first", atTheCheck: true, order: snapshotFirst,
			when: "before it checks the working copy after its change"},
		{name: "held at the check after the change, the change's operation merged first", atTheCheck: true, order: changeFirst,
			when: "before it checks the working copy after its change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPodWorkspace(t, jj)
			w.as("implementer", "jj", "metaedit", "--update-author")
			w.write(overlapEdits)
			lock := filepath.Join(w.dir, shim.WorkingCopyLock)
			scratch := t.TempDir()
			snapshotted, held := filepath.Join(scratch, "snapshotted"), filepath.Join(scratch, "held")
			var cases string
			if tc.atTheCheck {
				cases = overlappedChange(filepath.Join(scratch, "overlapped"), tc.order, pauseForTheLock(snapshotted, held))
			}
			bin, log := recordingJJ(t, jj, cases)
			p, shim := w.startShim(bin)

			var release func()
			if !tc.atTheCheck {
				// The snapshot records the edits and ends; a real jj blocks on the file the
				// adoption waits on, and the test then holds that file as a snapshot does.
				w.as("implementer", "jj", "status")
				w.requireJJWaitsFor(lock)
				release = holdWorkingCopyLock(t, lock)
			}
			p.send(t, shimwire.AdoptWorkingCopy{ID: "adopt", JJUser: "tester", JJEmail: "tester@example.test", TimeoutMs: commandBudgetMillis(t)})
			if tc.atTheCheck {
				// The recording jj's snapshot has ended and its metaedit waits for held: the test
				// takes the lock between the two, so the check after the change finds it held.
				testwait.Until(t, "the recording jj's snapshot beside the adoption's change to end", func() (string, bool) {
					_, err := os.Stat(snapshotted)
					return "the shim's log: " + shim.log.String(), err == nil
				})
				release = holdWorkingCopyLock(t, lock)
				if err := os.WriteFile(held, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			waits := "the adoption waits for jj's working-copy lock " + lock + ", which a jj command that snapshots the workspace holds, " + tc.when + ":"
			shim.log.await(t, waits, 1)
			// change is where in what jj ran the change is: the last command when the adoption
			// writes its wait at the check after its change, which waits before its first read.
			change := -1
			if tc.atTheCheck {
				ran := commandsRan(t, log)
				change = len(ran) - 1
				if !strings.Contains(ran[change], " metaedit ") {
					t.Errorf("when the adoption logged its wait %s, jj had last run %q, want the change's metaedit: the check reads only once the lock is free; jj ran:\n%s",
						tc.when, ran[change], strings.Join(ran, "\n"))
				}
			}
			release()
			frame := p.next(t)
			got, ok := frame.(shimwire.AdoptWorkingCopyResult)
			if !ok {
				t.Fatalf("the shim answered %#v, want the adoption's result", frame)
			}

			if shim.log.count(waits) != 1 {
				t.Errorf("the shim's log does not say once that the adoption waited for jj's working-copy lock %s; log:\n%s", tc.when, shim.log)
			}
			if tc.atTheCheck {
				if !w.merged() {
					t.Fatalf("the repository's operation log holds no merge of two operations: the overlap was not made; log:\n%s", shim.log)
				}
				ran := commandsRan(t, log)
				if !slices.ContainsFunc(ran[change+1:], func(command string) bool { return strings.Contains(command, " debug working-copy ") }) {
					t.Errorf("jj ran no debug working-copy after the change, want the check after the change to read the working copy once the lock was free; jj ran:\n%s",
						strings.Join(ran, "\n"))
				}
			} else {
				for _, command := range commandsRan(t, log) {
					if !strings.Contains(command, "--ignore-working-copy") {
						t.Errorf("the adoption ran jj %s without --ignore-working-copy after the snapshot it waited for", command)
					}
				}
			}
			w.requireAdopted(got, shim.log, overlapEdits)
		})
	}
}

// The adoption runs its change at most three times in all. Where a jj command rewrites @ after each of
// its changes, here a metaedit under the previous role's identity right after each of the
// adoption's own, the check after the third change still finds @ authored by that role, and the
// adoption refuses, naming what that check found; it ran its change three times.
func TestAnAdoptionOverwrittenAfterEveryChangeRefusesNamingWhatItFound(t *testing.T) {
	useCommandBudget(t)
	jj := fixturegit.PinnedJJ(t)
	w := newPodWorkspace(t, jj)
	w.as("implementer", "jj", "metaedit", "--update-author")
	bin, log := recordingJJ(t, jj, "*' metaedit '*)\n\"$REAL\" \"$@\" || exit $?\n"+
		"JJ_USER=implementer JJ_EMAIL=implementer@example.test exec \"$REAL\" --ignore-working-copy metaedit --update-author -r @ ;;\n")

	got, shim := w.adoptWith("tester", bin, commandBudgetMillis(t))
	if got.OK || !strings.Contains(got.Error, "ran its change 3 times") || !strings.Contains(got.Error, "found @ authored by implementer <implementer@example.test>") {
		t.Fatalf("the shim answered %#v, want a refusal after three changes naming @'s author; log:\n%s", got, shim.log)
	}
	if n := countLines(commandsRan(t, log), " metaedit "); n != 3 {
		t.Errorf("the adoption ran its metaedit %d time(s), want 3", n)
	}
}

// holdLock takes the exclusive flock of the file at path for the rest of the test, as another
// frame holds the workspace lock.
func holdLock(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock %s: %v", path, err)
	}
}

// holdWorkingCopyLock takes jj's working-copy lock, the exclusive flock of the file at path, as a
// jj command that snapshots the workspace holds it, and answers its release, which lets it go as
// jj and takeLock do: it removes the file, then unlocks and closes it, so a wait that opened the
// removed file tries again on a new one. The release runs at the test's end too, so a test that
// fails lets the lock go; a second call does nothing.
func holdWorkingCopyLock(t *testing.T, path string) (release func()) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fd := int(file.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		t.Fatalf("flock %s: %v", path, err)
	}
	release = sync.OnceFunc(func() {
		_ = os.Remove(path)
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = file.Close()
	})
	t.Cleanup(release)
	return release
}

// lockProbeSpan is how long a real `jj status`, started while the test holds the file the adoption
// waits on, must go on without ending. A jj that locks another file ends its status in a pod's
// small workspace well within it, and a jj that honours the lock never ends while the test holds
// it, so the probe cannot fail on a slow runner.
const lockProbeSpan = 2 * time.Second

// requireJJWaitsFor holds that a real jj takes lock, the file the adoption waits on: with the test
// holding it as holdWorkingCopyLock does, the pinned jj's `jj status` of the workspace, under the
// implementer's identity, does not end within lockProbeSpan, and once the test lets the file go it
// ends with success. A jj release that moves or changes its working-copy lock fails here, rather
// than leaving the adoption to wait on a file no jj holds.
func (w podWorkspace) requireJJWaitsFor(lock string) {
	w.t.Helper()
	release := holdWorkingCopyLock(w.t, lock)
	status := exec.Command(w.jj, "status")
	status.Dir, status.Env = w.dir, w.runner("implementer").Env
	var output bytes.Buffer
	status.Stdout, status.Stderr = &output, &output
	if err := status.Start(); err != nil {
		w.t.Fatalf("start a real jj status: %v", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- status.Wait() }()
	if testwait.Holds(lockProbeSpan, testwait.Poll, func() bool { return len(ended) == 1 }) {
		err := <-ended
		w.t.Fatalf("real jj does not take the lock the adoption waits on, %s: a jj status started while the test held that file ended "+
			"within %s (error: %v); jj printed:\n%s", lock, lockProbeSpan, err, output.String())
	}
	release()
	if err := testwait.Receive(w.t, "the real jj status to end once the test let go of "+lock, ended); err != nil {
		w.t.Fatalf("the real jj status failed once the test let go of %s: %v; jj printed:\n%s", lock, err, output.String())
	}
}

// The adoption, the workspace read and the start at the branch each hold the workspace lock
// (.jj/legion-workspace.lock) from before their first jj command until their last one has ended,
// across every role's shim of the workspace. A lock held past the adoption's whole budget, or
// past the start's, refuses that frame before it runs any jj command, with a reason that names the
// lock and the wait, and the shim's log says once that it waited: the budget is spent on the
// shim's clock once that line is there. A workspace read sent to another role's shim while an
// adoption holds the lock says once that it waits, and runs its first jj command, the read's one
// snapshot, only once the adoption's last command has ended. So does an adoption sent to another
// role's shim while a workspace read or a start at the branch holds the lock: it says once that it
// waits, runs no jj command while the holder's last one runs, and runs its first once that one has
// ended.
func TestTheWorkspaceLockKeepsTheAdoptionAndTheWorkspaceReadApart(t *testing.T) {
	useCommandBudget(t)
	t.Run("the lock held past the adoption's budget", func(t *testing.T) {
		// A workspace needs no more than its .jj directory for the lock, and the adoption runs no
		// jj at all.
		w := podWorkspace{t: t, home: t.TempDir(), dir: t.TempDir()}
		if err := os.Mkdir(filepath.Join(w.dir, ".jj"), 0o755); err != nil {
			t.Fatal(err)
		}
		lock := filepath.Join(w.dir, ".jj", "legion-workspace.lock")
		holdLock(t, lock)
		bin, log := recordingJJ(t, "jj-is-never-run", "")

		p, shim := w.startShim(bin)
		p.send(t, shimwire.AdoptWorkingCopy{ID: "adopt", JJUser: "tester", JJEmail: "tester@example.test", TimeoutMs: 1_500})
		shim.log.await(t, "the adoption waits for the workspace lock "+lock, 1)
		shim.clock.spendBudget(t, 1_500*time.Millisecond)
		got, ok := p.next(t).(shimwire.AdoptWorkingCopyResult)
		if !ok || got.OK || !strings.Contains(got.Error, "the workspace lock "+lock+" was still held") || !strings.Contains(got.Error, "its budget of 1.5s") {
			t.Fatalf("the shim answered %#v, want a refusal naming the workspace lock %s and the wait's bound; log:\n%s", got, lock, shim.log)
		}
		if ran, err := os.ReadFile(log); !os.IsNotExist(err) {
			t.Errorf("jj ran (%v):\n%s\nwant no jj command while the workspace lock is held", err, ran)
		}
		if n := shim.log.count("the adoption waits for the workspace lock " + lock); n != 1 {
			t.Errorf("the shim's log says %d time(s) that the adoption waits for the workspace lock, want once:\n%s", n, shim.log)
		}
	})

	t.Run("the lock held past a start at the branch's budget", func(t *testing.T) {
		// The start's first jj command snapshots the working copy, so a start that ran it while
		// an adoption held the lock would be the overlap the lock is for; it runs no jj at all. The
		// workspace is in the directory workspace.Location gives WIDGETS-42, from whose name the shim
		// reads that legion/WIDGETS-42 is its issue's own branch (startsAtBranch), so the start
		// reaches the lock.
		located, err := workspace.Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
		if err != nil {
			t.Fatal(err)
		}
		w := podWorkspace{t: t, home: t.TempDir(), dir: located.Dir}
		if err := os.MkdirAll(filepath.Join(w.dir, ".jj"), 0o755); err != nil {
			t.Fatal(err)
		}
		lock := filepath.Join(w.dir, ".jj", "legion-workspace.lock")
		holdLock(t, lock)
		bin, log := recordingJJ(t, "jj-is-never-run", "")
		starting, shim := w.startShim(bin)

		starting.send(t, shimwire.StartAtBranch{ID: "start", Bookmark: "legion/WIDGETS-42", Base: "main",
			MergedHead: strings.Repeat("a", 40), TimeoutMs: 1_500})
		shim.log.await(t, "the start at the branch waits for the workspace lock "+lock, 1)
		shim.clock.spendBudget(t, 1_500*time.Millisecond)
		got, ok := starting.next(t).(shimwire.StartAtBranchResult)
		if !ok || got.OK || !strings.Contains(got.Error, "the workspace lock "+lock+" was still held") || !strings.Contains(got.Error, "its budget of 1.5s") {
			t.Fatalf("the shim answered %#v, want a refusal of the start naming the workspace lock %s and the wait's bound; log:\n%s", got, lock, shim.log)
		}
		if ran, err := os.ReadFile(log); !os.IsNotExist(err) {
			t.Errorf("jj ran (%v):\n%s\nwant no jj command while the workspace lock is held", err, ran)
		}
		if n := shim.log.count("the start at the branch waits for the workspace lock " + lock); n != 1 {
			t.Errorf("the shim's log says %d time(s) that the start waits for the workspace lock, want once:\n%s", n, shim.log)
		}
	})

	t.Run("a workspace read waits for an adoption that holds it", func(t *testing.T) {
		jj := fixturegit.PinnedJJ(t)
		w := newPodWorkspace(t, jj)
		release := filepath.Join(t.TempDir(), "release")
		// The adoption's metaedit waits for the test, so the adoption holds the lock meanwhile.
		bin, log := recordingJJ(t, jj, "*' metaedit '*) while [ ! -e "+shellQuoted(release)+" ]; do sleep 0.01; done ;;\n")
		adopting, _ := w.startShim(bin)
		reading, reader := w.startShim(bin)

		adopting.send(t, shimwire.AdoptWorkingCopy{ID: "adopt", JJUser: "tester", JJEmail: "tester@example.test", TimeoutMs: commandBudgetMillis(t)})
		testwait.Until(t, "the adoption to reach its metaedit", func() (string, bool) {
			data, _ := os.ReadFile(log)
			return string(data), strings.Contains(string(data), " metaedit ")
		})
		reading.send(t, shimwire.WorkspaceWork{ID: "read", Issue: "WIDGETS-42", TimeoutMs: commandBudgetMillis(t)})
		reader.log.await(t, "the workspace read waits for the workspace lock "+filepath.Join(w.dir, ".jj", "legion-workspace.lock"), 1)
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Fatal(err)
		}

		if got, ok := adopting.next(t).(shimwire.AdoptWorkingCopyResult); !ok || !got.OK {
			t.Fatalf("the adopting shim answered %#v, want a successful adoption", got)
		}
		if got, ok := reading.next(t).(shimwire.WorkspaceWorkResult); !ok || !got.OK {
			t.Fatalf("the reading shim answered %#v, want a successful read", got)
		}
		// Every command of the adoption carries --ignore-working-copy, and the read's first, its
		// snapshot, does not: nothing but the read's second command may follow that one.
		ran := commandsRan(t, log)
		first := slices.IndexFunc(ran, func(command string) bool { return !strings.Contains(command, "--ignore-working-copy") })
		if first < 0 {
			t.Fatalf("the read's snapshot never ran; jj ran:\n%s", strings.Join(ran, "\n"))
		}
		for _, command := range ran[first+1:] {
			if !strings.Contains(command, "working_copies()") {
				t.Errorf("jj ran %q after the read's first command, want only the read's own second command; jj ran:\n%s", command, strings.Join(ran, "\n"))
			}
		}
	})

	for _, holder := range []struct {
		name string
		// what is the holder as its shim names it, and request its frame.
		what    string
		request shimwire.Frame
		// last is in the holder's last jj command, as the recording jj's case reads it (" $* "),
		// and in no other command of either frame's. The recording jj holds that command until
		// the test lets it go, and then runs then, shell of its own ("" for the real jj).
		last, then string
		// answered holds the holder's answer.
		answered func(t *testing.T, frame shimwire.Frame)
	}{
		{name: "an adoption waits for a workspace read that holds it", what: "workspace read",
			request: shimwire.WorkspaceWork{ID: "read", Issue: "WIDGETS-42", TimeoutMs: commandBudgetMillis(t)},
			// The read's second command lists the work commits (workspace.WorkRevset).
			last: "working_copies()",
			answered: func(t *testing.T, frame shimwire.Frame) {
				if got, ok := frame.(shimwire.WorkspaceWorkResult); !ok || !got.OK {
					t.Fatalf("the reading shim answered %#v, want a successful read", frame)
				}
			}},
		{name: "an adoption waits for a start at the branch that holds it", what: "start at the branch",
			request: shimwire.StartAtBranch{ID: "start", Bookmark: "legion/WIDGETS-42", Base: "main",
				MergedHead: strings.Repeat("a", 40), TimeoutMs: commandBudgetMillis(t)},
			// The start's fetch, its third command, is its last here: the recording jj fails it as a
			// fetch from an origin out of reach fails (the clone's origin is GitHub's URL).
			last: " git fetch ", then: "echo 'Error: origin is out of reach' >&2; exit 1",
			answered: func(t *testing.T, frame shimwire.Frame) {
				if got, ok := frame.(shimwire.StartAtBranchResult); !ok || got.OK || !strings.Contains(got.Error, "origin is out of reach") {
					t.Fatalf("the starting shim answered %#v, want the start's refusal at its fetch, its last command", frame)
				}
			}},
	} {
		t.Run(holder.name, func(t *testing.T) {
			jj := fixturegit.PinnedJJ(t)
			w := newPodWorkspace(t, jj)
			release := filepath.Join(t.TempDir(), "release")
			bin, log := recordingJJ(t, jj, "*'"+holder.last+"'*) while [ ! -e "+shellQuoted(release)+" ]; do sleep 0.01; done\n"+holder.then+" ;;\n")
			holding, _ := w.startShim(bin)
			adopting, adopter := w.startShim(bin)

			holding.send(t, holder.request)
			held := testwait.Until(t, "the "+holder.what+"'s last jj command to wait for the test", func() ([]string, bool) {
				data, _ := os.ReadFile(log)
				ran := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
				return ran, strings.Contains(" "+ran[len(ran)-1]+" ", holder.last)
			})
			adopting.send(t, shimwire.AdoptWorkingCopy{ID: "adopt", JJUser: "tester", JJEmail: "tester@example.test", TimeoutMs: commandBudgetMillis(t)})
			// An adoption that does not wait runs its first jj command at once, which ends this
			// wait as its line would.
			waits := "the adoption waits for the workspace lock " + filepath.Join(w.dir, ".jj", "legion-workspace.lock")
			testwait.Until(t, "the adoption to wait for the workspace lock or to run a jj command", func() (string, bool) {
				return "the adopting shim's log: " + adopter.log.String(), adopter.log.count(waits) > 0 || len(commandsRan(t, log)) > len(held)
			})
			if ran := commandsRan(t, log); len(ran) > len(held) {
				t.Fatalf("jj ran %q while the %s's last command ran, want no command of the adoption's until that one has ended; jj ran:\n%s",
					ran[len(held):], holder.what, strings.Join(ran, "\n"))
			}
			if n := adopter.log.count(waits); n != 1 {
				t.Errorf("the adopting shim's log says %d time(s) that the adoption waits for the workspace lock, want once:\n%s", n, adopter.log)
			}
			if err := os.WriteFile(release, nil, 0o644); err != nil {
				t.Fatal(err)
			}

			holder.answered(t, holding.next(t))
			if got, ok := adopting.next(t).(shimwire.AdoptWorkingCopyResult); !ok || !got.OK {
				t.Fatalf("the adopting shim answered %#v, want a successful adoption", got)
			}
			// The holder runs nothing after its last command, and every command of the adoption
			// carries --ignore-working-copy: after the holder's commands come the adoption's alone.
			ran := commandsRan(t, log)
			if len(ran) == len(held) {
				t.Fatalf("the adoption ran no jj command; jj ran:\n%s", strings.Join(ran, "\n"))
			}
			for _, command := range ran[len(held):] {
				if !strings.Contains(command, "--ignore-working-copy") {
					t.Errorf("jj ran %q after the %s's last command, want only the adoption's commands; jj ran:\n%s", command, holder.what, strings.Join(ran, "\n"))
				}
			}
		})
	}
}
