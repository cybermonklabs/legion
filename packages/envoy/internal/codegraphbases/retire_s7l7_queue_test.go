package codegraphbases

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"golang.org/x/sys/unix"
)

// TestRetirementReportsAReplacedHeldIndexOverdue checks spec v35 line 600 and
// recheck finding M1. A reader holds the index when it is queued, so the receipt
// stores it as held. In the "replaced" arm the reader closes and the index
// directory is renamed away and replaced by another directory at the same path,
// so no probe can confirm the stored holder any more and the owner's attempts stop
// with UNKNOWN. At the deadline the entry is still pending and must be reported
// overdue. The "reader-stays" arm is the control: the same entry with the
// directory unchanged and the reader still open is not reported overdue.
func TestRetirementReportsAReplacedHeldIndexOverdue(t *testing.T) {
	for _, arm := range []string{"replaced", "reader-stays"} {
		t.Run(arm, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("CODEGRAPH_DIR", "")
			c, checkout, index, _ := retireFixture(t)
			cli, calls := retirementUnknownCLI(t)
			c.CodeGraph = cli
			queued := time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC)
			fake := clocktest.New(queued)
			c.retirementClock = fake
			reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
			defer reader.Close()
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			var first retirementSyncLog
			stop := startRetirementOwner(t, c, &first)
			awaitRetirementLog(t, "the owner finds the reader", &first, errLegacyBusy.Error())
			awaitRetirementAttemptEnd(t, pending)
			stepRetirementOwner(t, fake, retirementPoll, pending)
			stop()
			stored, err := readJSONFile[pendingIndexDeletion](pending)
			if holder := stored.Holders[filepath.Base(index)]; err != nil || !holder.Held || !holder.ObservedAt.Equal(queued) {
				t.Fatalf("premise: the receipt does not store the index as held since the queue time: %+v, %v", stored, err)
			}
			if arm == "replaced" {
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(index, filepath.Join(filepath.Dir(checkout), "parked-index")); err != nil {
					t.Fatal(err)
				}
				for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
					lifecycleWrite(t, filepath.Join(index, legacyDatabase+suffix), "replacement")
				}
				var second retirementSyncLog
				status := calls("status")
				stop = startRetirementOwner(t, c, &second)
				awaitRetirementState(t, "the owner's attempt on the replaced directory", func() (string, bool) {
					return second.String(), calls("status") > status && strings.Contains(second.String(), "UNKNOWN")
				})
				awaitRetirementAttemptEnd(t, pending)
				for range 5 {
					stepRetirementOwner(t, fake, time.Minute, pending)
				}
				stop()
				stuck, err := readJSONFile[pendingIndexDeletion](pending)
				if err != nil || !stuck.Holders[filepath.Base(index)].Held {
					t.Fatalf("premise: the attempts on the replaced directory did not leave the entry pending with its stored holder: %+v, %v: %s", stuck, err, second.String())
				}
			}
			fake.Advance(queued.Add(2 * time.Hour).Sub(fake.Now()))
			want := "still pending past its retirement deadline " + queued.Add(time.Hour).Format(time.RFC3339)
			var report bytes.Buffer
			reporter := c
			reporter.Log = &report
			listed, err := reporter.listPendingRetirements(filepath.Join(c.Root, pendingDeletions))
			if err != nil || len(listed) != 1 {
				t.Fatalf("premise: the queue does not list the one entry: %+v, %v", listed, err)
			}
			reporter.reportRetirementDeadlines(listed, nil, nil)
			if got := strings.Contains(report.String(), want); got != (arm == "replaced") {
				t.Errorf("at %s the detector reported overdue=%t, want %t (%q): %s", fake.Now().Format(time.RFC3339), got, arm == "replaced", want, report.String())
			}
			if arm == "replaced" {
				var overdue bytes.Buffer
				collector := c
				collector.Log = &overdue
				if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
					t.Logf("collector: %v", err)
				}
				if !strings.Contains(overdue.String(), want) {
					t.Errorf("the collector at %s did not report the stuck entry overdue, want %q: %s", fake.Now().Format(time.RFC3339), want, overdue.String())
				}
			}
			assertLegacyIndex(t, index, true)
		})
	}
}

// TestRetirementOwnerRunsNoStatusWhileEverySlotIsBusy checks the cost of a slot
// refusal (tester round 3, note a). Every checkout-worker slot is held, so the
// owner's first attempt is refused a verifier slot. While the slots stay busy the
// owner runs no further `status` for the entry. Once one slot is free, the
// retirement goes ahead after at most one poll.
func TestRetirementOwnerRunsNoStatusWhileEverySlotIsBusy(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, index, _ := retireFixture(t)
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("S7L7_CALLS", calls)
	c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'status --json' ]; then
  printf 'status\n' >> "$S7L7_CALLS"
  printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
  exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
printf 'check\n' >> "$S7L7_CALLS"
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
`)
	count := func(kind string) int {
		body, err := os.ReadFile(calls)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(body), kind+"\n")
	}
	fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
	c.retirementClock = fake
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	queue := filepath.Join(c.Root, pendingDeletions)
	var slots []*os.File
	for i := range retirementCheckoutWorkers {
		slot := filepath.Join(queue, fmt.Sprintf("collection-worker-%d.lock", i))
		lifecycleWrite(t, slot, "")
		slots = append(slots, lifecycleFlock(t, slot, unix.LOCK_EX))
	}
	defer func() {
		for _, slot := range slots {
			slot.Close()
		}
	}()
	enqueued := count("status")
	var log retirementSyncLog
	stop := startRetirementOwner(t, c, &log)
	awaitRetirementState(t, "the owner's first attempt", func() (string, bool) {
		return log.String(), count("status") > enqueued
	})
	awaitRetirementAttemptEnd(t, pending)
	first := count("status")
	window := 20
	for range window {
		stepRetirementOwner(t, fake, retirementPoll, pending)
	}
	if extra := count("status") - first; extra != 0 || count("check") != 0 {
		t.Errorf("while every slot stayed busy for %d polls (%s of the fake clock) the owner ran status %d more times and %d checks, want 0 and 0: %s",
			window, time.Duration(window)*retirementPoll, extra, count("check"), log.String())
	}
	db := filepath.Join(index, legacyDatabase)
	lifecycleExists(t, db, true)
	if err := slots[len(slots)-1].Close(); err != nil {
		t.Fatal(err)
	}
	slots = slots[:len(slots)-1]
	freed := fake.Now()
	stepRetirementOwner(t, fake, retirementPoll, pending)
	awaitRetirementState(t, "the retirement one poll after a slot is free, with no further step of the fake clock", func() (string, bool) {
		_, err := os.Lstat(db)
		return fmt.Sprintf("database: %v, fake clock %s after the release, log: %s", err, fake.Now().Sub(freed), log.String()), errors.Is(err, os.ErrNotExist)
	})
	stop()
	assertLegacyIndex(t, index, false)
}

// TestRetirementChecksAForeignWorktreeIndexAgainstTheStatusIndex checks spec v35
// line 263 (tester round 3, note b). In a linked worktree, a
// `.codegraph-worktree-<hash>` directory whose hash is not the checkout's own (the
// omp tool made it when the worktree had another path) is a per-checkout index, and
// the content check that decides its deletion is the check of the checkout's
// overlay, the index that `status --json` names. The fake verifier answers for the
// status index only; a request for any other directory finds no overlay there. After
// a match the foreign index is deleted; the "mismatch" arm is the control, where the
// verified mismatch keeps it.
func TestRetirementChecksAForeignWorktreeIndexAgainstTheStatusIndex(t *testing.T) {
	for _, answer := range []string{"match", "mismatch"} {
		t.Run(answer, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("CODEGRAPH_DIR", "")
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(root, "repo")
			if err := os.Mkdir(repo, 0755); err != nil {
				t.Fatal(err)
			}
			initConsumerGitFixture(t, repo)
			checkout := filepath.Join(root, "worktree")
			for _, args := range [][]string{
				{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-qm", "base"},
				{"worktree", "add", "--detach", checkout},
			} {
				if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %q: %v: %s", args, err, out)
				}
			}
			fingerprint := func(path string) string {
				return fmt.Sprintf("%x", sha256.Sum256([]byte(path)))[:24]
			}
			foreignName := ".codegraph-worktree-" + fingerprint(filepath.Join(root, "worktree-before-a-move"))
			if foreignName == ".codegraph-worktree-"+fingerprint(checkout) {
				t.Fatal("premise: the foreign fingerprint equals the checkout's own")
			}
			status := filepath.Join(checkout, ".fixture-index")
			foreign := filepath.Join(checkout, foreignName)
			for _, index := range []string{status, foreign} {
				for _, suffix := range []string{"", "-wal", "-shm", ".flock"} {
					lifecycleWrite(t, filepath.Join(index, legacyDatabase+suffix), "legacy")
				}
			}
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("LIFECYCLE_CHECKOUT", checkout)
			t.Setenv("LIFECYCLE_INDEX_PATH", status)
			t.Setenv("S7L7_CALLS", calls)
			t.Setenv("S7L7_ANSWER", answer)
			c := Consumer{Root: t.TempDir(), CodeGraph: lifecycleCLI(t, `
if [ "$*" = 'status --json' ]; then
  [ "$PWD" = "$LIFECYCLE_CHECKOUT" ] || exit 11
  printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
  exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
while IFS= read -r request; do
  case "$request" in
    *"\"checkout\":\"$LIFECYCLE_CHECKOUT\""*) ;;
    *) exit 16 ;;
  esac
  directory=$(printf '%s\n' "$request" | sed -n 's/.*"directory":"\([^"]*\)".*/\1/p')
  printf '%s\n' "${directory:-default}" >> "$S7L7_CALLS"
  if [ -n "$directory" ] && [ "$LIFECYCLE_CHECKOUT/$directory" != "$LIFECYCLE_INDEX_PATH" ]; then
    printf '{"indexPath":"%s/%s","mode":"shared","state":"uninitialized","contentCheck":"unknown","unreadable":["."]}\n' "$LIFECYCLE_CHECKOUT" "$directory"
  elif [ "$S7L7_ANSWER" = match ]; then
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$LIFECYCLE_INDEX_PATH"
  else
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"mismatch","mismatched":["indexed.go"]}\n' "$LIFECYCLE_INDEX_PATH"
  fi
done
`)}
			queued := time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC)
			fake := clocktest.New(queued)
			c.retirementClock = fake
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if _, ok := record.Removals[foreignName]; err != nil || !ok {
				t.Fatalf("premise: the enqueue did not witness the foreign worktree index: %+v, %v", record, err)
			}
			requests := func() string {
				body, err := os.ReadFile(calls)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return string(body)
			}
			var log retirementSyncLog
			stop := startRetirementOwner(t, c, &log)
			awaitRetirementState(t, "the owner's locked check of both indexes", func() (string, bool) {
				_, err := os.Stat(pending)
				return fmt.Sprintf("verifier requests %q, receipt: %v, owner log: %s", requests(), err, log.String()),
					errors.Is(err, os.ErrNotExist) || strings.Count(requests(), "\n") >= 2
			})
			awaitRetirementAttemptEnd(t, pending)
			stop()
			_, err = os.Lstat(filepath.Join(foreign, legacyDatabase))
			present := err == nil
			if present == (answer == "match") {
				fake.Advance(queued.Add(time.Hour).Sub(fake.Now()))
				var report bytes.Buffer
				reporter := c
				reporter.Log = &report
				listed, listErr := reporter.listPendingRetirements(filepath.Join(c.Root, pendingDeletions))
				reporter.reportRetirementDeadlines(listed, nil, nil)
				t.Errorf("after a %s of the status index the foreign worktree index present=%t; verifier requests %q; detector at %s: %q (%v); owner log: %s",
					answer, present, requests(), fake.Now().Format(time.RFC3339), report.String(), listErr, log.String())
			}
			assertLegacyIndex(t, status, answer != "match")
		})
	}
}
