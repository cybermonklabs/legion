package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"golang.org/x/sys/unix"
)

func TestRetirementReceiptFormats(t *testing.T) {
	for _, tc := range []struct {
		name, wire        string
		legacy, witnessed bool
		retry             bool
	}{
		{name: "unversioned-path", wire: `{"checkout":"/checkout"}`},
		{
			name: "unversioned-identity", legacy: true,
			wire: `{"checkout":"/checkout","checkoutIdentity":{"device":2,"inode":10},"removals":{".codegraph":{"directory":{"device":2,"inode":11},"lock":{"device":2,"inode":12}}}}`,
		},
		{
			name: "unversioned-token", witnessed: true,
			wire: `{"checkout":"/checkout","checkoutToken":"0123456789abcdef0123456789abcdef","removals":{".codegraph":{"directory":{"device":2,"inode":11},"directoryPath":"/checkout/.codegraph","directoryToken":"0123456789abcdef0123456789abcdfe","lock":{"device":0,"inode":0}}}}`,
		},
		{
			name: "unversioned-retry", retry: true,
			wire: `{"checkout":"/checkout","checkoutToken":"0123456789abcdef0123456789abcdef","retryTargets":{".codegraph":{"path":"/checkout/.codegraph","identity":{"device":2,"inode":11},"alias":".codegraph"}}}`,
		},
		{
			name: "version-1-token", witnessed: true,
			wire: `{"version":1,"checkout":"/checkout","checkoutToken":"0123456789abcdef0123456789abcdef","removals":{".codegraph":{"directory":{"device":2,"inode":11},"directoryPath":"/checkout/.codegraph","directoryToken":"0123456789abcdef0123456789abcdfe","lock":{"device":0,"inode":0}}}}`,
		},
		{
			name: "version-1-retry", retry: true,
			wire: `{"version":1,"checkout":"/checkout","checkoutToken":"0123456789abcdef0123456789abcdef","retryTargets":{".codegraph":{"path":"/checkout/.codegraph","identity":{"device":2,"inode":11},"alias":".codegraph"}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var record pendingIndexDeletion
			if err := decodeStoreRecord([]byte(tc.wire), &record); err != nil {
				t.Fatal(err)
			}
			removal := record.Removals[".codegraph"]
			if record.Checkout != "/checkout" || record.legacyCheckout() != tc.legacy || removal.legacyFormat() != tc.legacy ||
				completeRetirementDirectoryIdentity(removal) != tc.witnessed || (record.RetryTargets[".codegraph"].Path == "/checkout/.codegraph") != tc.retry {
				t.Fatalf("receipt decoded as the wrong shape: %+v", record)
			}
			body, err := json.Marshal(record)
			if err != nil || string(body) != tc.wire {
				t.Fatalf("encoded %s, want %s: %v", body, tc.wire, err)
			}
		})
	}
}

func TestRetirementRefusesUnknownReceiptVersion(t *testing.T) {
	for _, version := range []string{"2", "0", "null", `"1"`} {
		for _, command := range []string{"gc", "retire-index"} {
			t.Run(version+"/"+command, func(t *testing.T) {
				c, checkout, index, _ := retireFixture(t)
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				pending := retirePendingFile(c, checkout)
				fields, err := readJSONFile[map[string]json.RawMessage](pending)
				if err != nil {
					t.Fatal(err)
				}
				fields["version"] = json.RawMessage(version)
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				lifecycleWrite(t, pending, string(body))
				if command == "gc" {
					err = c.GC(t.Context(), strings.Repeat("a", 64))
				} else {
					err = c.RetireIndex(t.Context(), checkout)
				}
				if !errors.Is(err, errRetirementUnknown) || !strings.Contains(err.Error(), "UNKNOWN") {
					t.Errorf("receipt version %s: got %v, want UNKNOWN", version, err)
				}
				if got, err := os.ReadFile(pending); err != nil || !bytes.Equal(got, body) {
					t.Errorf("receipt version %s was modified: %v", version, err)
				}
				assertLegacyIndex(t, index, true)
			})
		}
	}
}

type retirementDeadlineLog func([]byte) (int, error)

func (log retirementDeadlineLog) Write(body []byte) (int, error) { return log(body) }

func TestRetirementReportsOverdueReceiptsFromProductionPaths(t *testing.T) {
	for _, path := range []string{"direct", "enqueue", "collector", "owner"} {
		t.Run(path, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			c.CodeGraph = retirementStatusCLI(t, `
case "$*" in
  'status --json') printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH" ;;
  'retirement-verifier --native-root-fd 3')
    printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"
    ;;
  *) exit 11 ;;
esac
`)
			queued := time.Date(2000, 1, 2, 3, 0, 0, 0, time.UTC)
			fake := clocktest.New(queued)
			c.retirementClock = fake
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var logs bytes.Buffer
			want := "still pending past its retirement deadline " + queued.Add(time.Hour).Format(time.RFC3339)
			pending := retirePendingFile(c, checkout)
			c.Log = retirementDeadlineLog(func(body []byte) (int, error) {
				if path == "owner" && bytes.Contains(body, []byte(want)) {
					stop()
				}
				return logs.Write(body)
			})
			collect := func() error { return c.GC(ctx, strings.Repeat("a", 64)) }
			switch path {
			case "direct":
				if err := c.RetireIndex(ctx, checkout); err != nil {
					t.Fatal(err)
				}
			case "enqueue":
				if err := c.QueueRetirement(ctx, checkout); err != nil {
					t.Fatal(err)
				}
			case "collector", "owner":
				reader := lifecycleFlock(t, filepath.Join(index, "codegraph.db.flock"), unix.LOCK_SH)
				if err := c.RetireIndex(ctx, checkout); err != nil {
					t.Fatal(err)
				}
				lifecycleRelease(t, reader)
				if path == "collector" {
					if err := collect(); err != nil {
						t.Fatal(err)
					}
				} else {
					fake.Advance(time.Hour + time.Second)
					if err := c.RunRetirementOwner(ctx, "deadline-control", nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || !record.QueuedAt.Equal(queued) || !record.deadline().Equal(queued.Add(time.Hour)) {
				t.Fatalf("expected the one-hour deadline from the queue time: got %+v, %v", record, err)
			}
			if record.Version != 1 {
				t.Fatalf("new receipt version = %d, want 1", record.Version)
			}
			if path != "owner" {
				fake.Advance(time.Hour + time.Second)
				if err := collect(); err != nil {
					t.Fatal(err)
				}
			}
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("overdue receipt did not report %q: %s", want, &logs)
			}
			t.Log(logs.String())
			assertLegacyIndex(t, index, true)
		})
	}
}

type retirementSyncLog struct {
	mu   sync.Mutex
	body bytes.Buffer
}

func (l *retirementSyncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.body.Write(p)
}

func (l *retirementSyncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.body.String()
}

func retirementUnknownCLI(t *testing.T) (string, func(kind string) int) {
	t.Helper()
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("R198_CALLS", calls)
	cli := lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		case "$request" in
			*'"budgetMS":2000,'*) printf 'warm\n' >> "$R198_CALLS" ;;
			*) printf 'check\n' >> "$R198_CALLS" ;;
		esac
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"
	done
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	printf 'status\n' >> "$R198_CALLS"
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
	return cli, func(kind string) int {
		body, err := os.ReadFile(calls)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(body), kind+"\n")
	}
}

func holdRetirementSidecar(t *testing.T, sidecar string, killed bool) (release func()) {
	t.Helper()
	if !killed {
		reader := lifecycleFlock(t, sidecar, unix.LOCK_SH)
		return func() {
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	holder := exec.Command("sh", "-c", `exec 9<"$1" && flock -s 9 && exec sleep 600`, "sh", sidecar)
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = holder.Process.Kill()
		_ = holder.Wait()
	})
	probe, err := os.Open(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	awaitRetirementState(t, "the reader process takes the sidecar lock", func() (string, bool) {
		err := unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			_ = unix.Flock(int(probe.Fd()), unix.LOCK_UN)
		}
		return fmt.Sprint(err), errors.Is(err, unix.EWOULDBLOCK)
	})
	return func() {
		if err := holder.Process.Signal(syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		_ = holder.Wait()
	}
}

func startRetirementOwner(t *testing.T, c Consumer, log *retirementSyncLog) (stop func()) {
	t.Helper()
	return startRetirementViewOwner(t, c, log, "fixture")
}

func startRetirementViewOwner(t *testing.T, c Consumer, log *retirementSyncLog, view string) (stop func()) {
	t.Helper()
	c.Log = log
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.RunRetirementOwner(ctx, view, nil) }()
	stopped := false
	stop = func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := awaitRetirementPass(t, "the owner to stop", done); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(stop)
	return stop
}

func awaitRetirementLog(t *testing.T, what string, log *retirementSyncLog, line string) {
	t.Helper()
	awaitRetirementState(t, what, func() (string, bool) {
		body := log.String()
		return body, strings.Contains(body, line)
	})
}

func awaitRetirementAttemptEnd(t *testing.T, pending string) {
	t.Helper()
	awaitRetirementState(t, "the attempt to release its receipt lock, read from this process's descriptors without taking the lock", func() (string, bool) {
		var lock unix.Stat_t
		if err := unix.Stat(pending+".lock", &lock); err != nil {
			return err.Error(), false
		}
		descriptors, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return err.Error(), false
		}
		for _, descriptor := range descriptors {
			var open unix.Stat_t
			if unix.Stat(filepath.Join("/proc/self/fd", descriptor.Name()), &open) != nil || open.Dev != lock.Dev || open.Ino != lock.Ino {
				continue
			}
			info, err := os.ReadFile(filepath.Join("/proc/self/fdinfo", descriptor.Name()))
			if err == nil && strings.Contains(string(info), "\nlock:") {
				return "descriptor " + descriptor.Name() + " holds the receipt lock", false
			}
		}
		return "no descriptor of this process holds the receipt lock", true
	})
}

func stepRetirementOwner(t *testing.T, fake *clocktest.Fake, step time.Duration, pending ...string) {
	t.Helper()
	next := fake.Now().Add(step)
	fake.Advance(step)
	fake.AwaitArmedAt(t, "the owner's poll after its sweep", next.Add(retirementPoll))
	for _, receipt := range pending {
		awaitRetirementAttemptEnd(t, receipt)
	}
}

func checkRetirementHour(t *testing.T, c Consumer, fake *clocktest.Fake, deadline time.Time) {
	t.Helper()
	collect := func(at time.Time) string {
		t.Helper()
		fake.Advance(at.Sub(fake.Now()))
		var log bytes.Buffer
		collector := c
		collector.Log = &log
		if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	if got := collect(deadline.Add(-retirementPoll)); strings.Contains(got, "past its retirement deadline") {
		t.Fatalf("the entry was overdue one poll before %s: %s", deadline.Format(time.RFC3339Nano), got)
	}
	want := "still pending past its retirement deadline " + deadline.Format(time.RFC3339)
	if got := collect(deadline); !strings.Contains(got, want) {
		t.Fatalf("the entry was not reported overdue at %s, want %q: %s", deadline.Format(time.RFC3339Nano), want, got)
	}
}

// TestRetirementHourStartsAtTheLastObservedHolder checks ruling 198 items 1, 2 and
// 5: a reader that takes the index after it is queued, and then closes it or dies
// by SIGKILL, starts the hour at the owner's last lock attempt that found it.
func TestRetirementHourStartsAtTheLastObservedHolder(t *testing.T) {
	for _, killed := range []bool{false, true} {
		name := "read-only reader closes"
		if killed {
			name = "reader killed by SIGKILL"
		}
		t.Run(name, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			cli, calls := retirementUnknownCLI(t)
			c.CodeGraph = cli
			fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			release := holdRetirementSidecar(t, filepath.Join(index, legacyLock), killed)
			fake.Advance(10 * time.Minute)
			var log retirementSyncLog
			stop := startRetirementOwner(t, c, &log)
			awaitRetirementLog(t, "the owner finds the reader", &log, errLegacyBusy.Error())
			lastHeld := fake.Now()
			release()
			fake.Advance(retirementPoll)
			awaitRetirementState(t, "the owner's locked check after the close", func() (string, bool) {
				return log.String(), calls("check") != 0
			})
			stop()
			checkRetirementHour(t, c, fake, lastHeld.Add(time.Hour))
			assertLegacyIndex(t, index, true)
		})
	}
}

// TestRetirementRestartStartsTheHourFromTheStoredHolderTime checks ruling 198 item 3:
// an owner that stops after it found a reader leaves that observation in the pending
// record, and an owner that starts after the close takes the hour from it. The reader
// takes the index after the enqueue, so the first owner sees a holder-state change,
// the only observation ruling 209 item 3 writes.
func TestRetirementRestartStartsTheHourFromTheStoredHolderTime(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	cli, calls := retirementUnknownCLI(t)
	c.CodeGraph = cli
	fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
	c.retirementClock = fake
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	fake.Advance(2 * time.Minute)
	lastHeld := fake.Now()
	var first retirementSyncLog
	stop := startRetirementOwner(t, c, &first)
	awaitRetirementLog(t, "the first owner finds the reader", &first, errLegacyBusy.Error())
	awaitRetirementAttemptEnd(t, retirePendingFile(c, checkout))
	stop()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	fake.Advance(28 * time.Minute)
	var second retirementSyncLog
	stop = startRetirementOwner(t, c, &second)
	awaitRetirementState(t, "the second owner's locked check", func() (string, bool) {
		return second.String(), calls("check") != 0
	})
	stop()
	checkRetirementHour(t, c, fake, lastHeld.Add(time.Hour))
	assertLegacyIndex(t, index, true)
}

// TestRetirementRetryHourWaitsForTheExclusiveHold checks ruling 198 item 4: a retry
// entry keeps its first queue time, and no hour runs while a writer holds the index
// directory exclusively. The hour starts at the last collection that found the hold.
func TestRetirementRetryHourWaitsForTheExclusiveHold(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	cli, _ := retirementUnknownCLI(t)
	c.CodeGraph = cli
	queued := time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC)
	fake := clocktest.New(queued)
	c.retirementClock = fake
	writer := lifecycleFlock(t, index, unix.LOCK_EX)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	if record, err := readJSONFile[pendingIndexDeletion](pending); err != nil || len(record.RetryTargets) != 1 || !record.QueuedAt.Equal(queued) {
		t.Fatalf("premise: the writer-held enqueue did not save one retry queued at %s: %+v, %v", queued, record, err)
	}
	var log bytes.Buffer
	collector := c
	collector.Log = &log
	var lastHeld time.Time
	for range 4 {
		fake.Advance(30 * time.Minute)
		lastHeld = fake.Now()
		if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(log.String(), "past its retirement deadline") {
			t.Fatalf("the hour ran out at %s while the writer held the index: %s", lastHeld.Format(time.RFC3339), &log)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	fake.Advance(10 * time.Minute)
	if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if record, err := readJSONFile[pendingIndexDeletion](pending); err != nil || !record.QueuedAt.Equal(queued) {
		t.Fatalf("the retry after the hold did not keep its first queue time %s: %+v, %v", queued, record, err)
	}
	checkRetirementHour(t, c, fake, lastHeld.Add(time.Hour))
	lifecycleExists(t, filepath.Join(index, legacyDatabase), true)
}

// TestRetirementOwnerKeepsTheHourFromRunningWhileAReaderStays is ruling 198 item 5's
// control for a holder that stays open: the deletion waits, no hour runs, and, under
// ruling 209 items 2 and 3, the owner runs no status and the pending record keeps the
// index held with the time the enqueue observed, unwritten while the holder state does
// not change.
func TestRetirementOwnerKeepsTheHourFromRunningWhileAReaderStays(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	cli, calls := retirementUnknownCLI(t)
	c.CodeGraph = cli
	fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
	c.retirementClock = fake
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	defer reader.Close()
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	queued := fake.Now()
	revision, enqueued := retirementRevision(t, retirePendingFile(c, checkout)), calls("status")
	var log retirementSyncLog
	stop := startRetirementOwner(t, c, &log)
	awaitRetirementLog(t, "the owner finds the reader", &log, errLegacyBusy.Error())
	for range 70 {
		stepRetirementOwner(t, fake, time.Minute)
	}
	stop()
	record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
	want := retirementIndexHolder{ObservedAt: queued, Held: true}
	if err != nil || record.Holders[filepath.Base(index)] != want || record.Revision != revision {
		t.Fatalf("the pending record does not keep the index held since %s at revision %d: %+v, %v", queued.Format(time.RFC3339), revision, record, err)
	}
	for _, line := range []string{"past its retirement deadline", "deadline at risk"} {
		if strings.Contains(log.String(), line) {
			t.Fatalf("the owner reported %q while the reader stayed: %s", line, log.String())
		}
	}
	if got := calls("check"); got != 0 {
		t.Fatalf("the owner ran %d locked checks while the reader stayed", got)
	}
	if got := calls("status") - enqueued; got != 0 {
		t.Fatalf("the owner ran status %d times while the reader it found stored as a holder stayed, want 0", got)
	}
	assertLegacyIndex(t, index, true)
}

// TestRetirementHourOfAnIndexClosedBeforeItIsQueued is ruling 198 item 5's control for
// an index that no process holds when it is queued: its hour starts at the queue time,
// whatever the index directory shows about the last close.
func TestRetirementHourOfAnIndexClosedBeforeItIsQueued(t *testing.T) {
	for _, tc := range []struct {
		name      string
		removeWAL bool
	}{
		{"read-only close leaves -wal and -shm", false},
		{"read-write close removes -wal and -shm", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			cli, _ := retirementUnknownCLI(t)
			c.CodeGraph = cli
			fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			if tc.removeWAL {
				for _, suffix := range []string{"-wal", "-shm"} {
					if err := os.Remove(filepath.Join(index, legacyDatabase+suffix)); err != nil {
						t.Fatal(err)
					}
				}
			}
			fake.Advance(30 * time.Minute)
			queued := fake.Now()
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			checkRetirementHour(t, c, fake, queued.Add(time.Hour))
			lifecycleExists(t, filepath.Join(index, legacyDatabase), true)
		})
	}
}

// TestRetirementOwnerLogsEachStateOncePerChange checks reviewer finding M1: while a
// reader holds the index, the owner's 250 ms poll runs no git or status probe and
// logs the held state once. A base-format receipt and an overdue receipt are also
// logged once, not once per poll, and the owner reruns status for an UNKNOWN entry
// on a backoff, not on every poll.
func TestRetirementOwnerLogsEachStateOncePerChange(t *testing.T) {
	const polls = 40
	repeated := func(log string) []string {
		seen := make(map[string]bool)
		var again []string
		for _, line := range strings.Split(strings.TrimSuffix(log, "\n"), "\n") {
			if seen[line] {
				again = append(again, line)
			}
			seen[line] = true
		}
		return again
	}
	t.Run("held index", func(t *testing.T) {
		c, checkout, index, _ := retireFixture(t)
		cli, calls := retirementUnknownCLI(t)
		c.CodeGraph = cli
		fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
		c.retirementClock = fake
		reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
		if err := c.QueueRetirement(t.Context(), checkout); err != nil {
			t.Fatal(err)
		}
		var log retirementSyncLog
		stop := startRetirementOwner(t, c, &log)
		awaitRetirementLog(t, "the owner finds the reader", &log, errLegacyBusy.Error())
		awaitRetirementAttemptEnd(t, retirePendingFile(c, checkout))
		first := calls("status")
		for range polls {
			stepRetirementOwner(t, fake, retirementPoll, retirePendingFile(c, checkout))
		}
		if got := calls("status"); got != first {
			t.Errorf("the owner ran status %d more times in %d polls while the reader held the index, want 0", got-first, polls)
		}
		if got := strings.Count(log.String(), errLegacyBusy.Error()); got != 1 {
			t.Errorf("the owner logged the held state %d times in %d polls, want 1: %s", got, polls, log.String())
		}
		if again := repeated(log.String()); len(again) != 0 {
			t.Errorf("the owner repeated %d log lines while the reader held the index: %q", len(again), again)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		fake.Advance(retirementPoll)
		awaitRetirementState(t, "the owner's full check after the reader closes", func() (string, bool) {
			return log.String(), calls("status") > first && calls("check") != 0
		})
		stop()
	})
	t.Run("base-format receipt", func(t *testing.T) {
		c, checkout, _, _ := retireFixture(t)
		fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
		c.retirementClock = fake
		lifecycleWrite(t, retirePendingFile(c, checkout), fmt.Sprintf("{\"checkout\":%q}\n", checkout))
		var log retirementSyncLog
		stop := startRetirementOwner(t, c, &log)
		const opaque = "no original checkout and index identities could be verified"
		awaitRetirementLog(t, "the owner reads the base-format receipt", &log, opaque)
		for range polls {
			stepRetirementOwner(t, fake, retirementPoll, retirePendingFile(c, checkout))
		}
		stop()
		if got := strings.Count(log.String(), opaque); got != 1 {
			t.Errorf("the owner logged the base-format receipt %d times in %d polls, want 1: %s", got, polls, log.String())
		}
		if again := repeated(log.String()); len(again) != 0 {
			t.Errorf("the owner repeated %d log lines: %q", len(again), again)
		}
	})
	t.Run("overdue receipt", func(t *testing.T) {
		c, checkout, _, _ := retireFixture(t)
		cli, calls := retirementUnknownCLI(t)
		c.CodeGraph = cli
		queued := time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC)
		fake := clocktest.New(queued)
		c.retirementClock = fake
		if err := c.QueueRetirement(t.Context(), checkout); err != nil {
			t.Fatal(err)
		}
		fake.Advance(90 * time.Minute)
		var log retirementSyncLog
		stop := startRetirementOwner(t, c, &log)
		overdue := "still pending past its retirement deadline " + queued.Add(time.Hour).Format(time.RFC3339)
		awaitRetirementLog(t, "the owner reports the overdue receipt", &log, overdue)
		awaitRetirementAttemptEnd(t, retirePendingFile(c, checkout))
		first := calls("status")
		for range polls {
			stepRetirementOwner(t, fake, retirementPoll, retirePendingFile(c, checkout))
		}
		stop()
		if got := calls("status") - first; got >= polls/4 {
			t.Errorf("the owner ran status %d times in %d polls for an UNKNOWN entry, want fewer than %d", got, polls, polls/4)
		}
		if got := strings.Count(log.String(), overdue); got != 1 {
			t.Errorf("the owner logged the overdue receipt %d times in %d polls, want 1: %s", got, polls, log.String())
		}
		if again := repeated(log.String()); len(again) != 0 {
			t.Errorf("the owner repeated %d log lines: %q", len(again), again)
		}
	})
}

// TestRetirementReportsTheDeadlineAtRiskWithItsQueuePosition checks spec line 693:
// a waiting entry whose remaining time is less than the read window and the report
// allowance logs "one-hour retirement deadline at risk" with its queue position, and
// the owner logs it once.
func TestRetirementReportsTheDeadlineAtRiskWithItsQueuePosition(t *testing.T) {
	for _, path := range []string{"collector", "owner"} {
		t.Run(path, func(t *testing.T) {
			c, _, _, _ := retireFixture(t)
			now := time.Date(2000, time.January, 2, 5, 0, 0, 0, time.UTC)
			fake := clocktest.New(now)
			c.retirementClock = fake
			root := t.TempDir()
			queued := make(map[string]time.Time)
			for i, ago := range []time.Duration{5 * time.Minute, 40 * time.Minute, 59*time.Minute + 30*time.Second, 30 * time.Minute} {
				checkout := filepath.Join(root, fmt.Sprintf("opaque-checkout-%d", i))
				pending := retirePendingFile(c, checkout)
				if err := os.MkdirAll(filepath.Dir(pending), 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeJSONFile(pending, pendingIndexDeletion{Checkout: checkout, QueuedAt: now.Add(-ago)}); err != nil {
					t.Fatal(err)
				}
				queued[checkout] = now.Add(-ago)
			}
			order := slices.SortedFunc(maps.Keys(queued), func(a, b string) int { return queued[a].Compare(queued[b]) })
			var log retirementSyncLog
			if path == "collector" {
				c.Log = &log
				if err := c.retryPendingRetirements(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				stop := startRetirementOwner(t, c, &log)
				awaitRetirementState(t, "the owner's attempt at each receipt", func() (string, bool) {
					body := log.String()
					return body, strings.Count(body, "no original checkout and index identities could be verified") >= len(order)
				})
				for range 8 {
					stepRetirementOwner(t, fake, retirementPoll)
				}
				stop()
			}
			atRisk := 0
			for position, checkout := range order {
				deadline := queued[checkout].Add(time.Hour)
				line := fmt.Sprintf("retire-index %q: one-hour retirement deadline at risk: deadline %s, queue position %d of %d",
					checkout, deadline.Format(time.RFC3339), position+1, len(order))
				want := 0
				if deadline.Sub(now) < retirementReadWindow+retirementReportAllowance {
					want = 1
					atRisk++
				}
				if got := strings.Count(log.String(), line); got != want {
					t.Errorf("logged %q %d times, want %d", line, got, want)
				}
			}
			if atRisk == 0 || atRisk == len(order) {
				t.Fatalf("premise: %d of %d entries are at risk, want some and not all", atRisk, len(order))
			}
			if strings.Count(log.String(), "deadline at risk") != atRisk || strings.Contains(log.String(), "past its retirement deadline") {
				t.Fatalf("unexpected deadline diagnostics: %s", log.String())
			}
		})
	}
}

func stepRetirementOwners(t *testing.T, fake *clocktest.Fake, owners int, pending string) {
	t.Helper()
	next := fake.Now().Add(retirementPoll)
	fake.Advance(retirementPoll)
	fake.AwaitArmedCountAt(t, "each owner's poll after its sweep", next.Add(retirementPoll), owners)
	awaitRetirementAttemptEnd(t, pending)
}

func retirementRevision(t *testing.T, pending string) uint64 {
	t.Helper()
	record, err := readJSONFile[pendingIndexDeletion](pending)
	if err != nil {
		t.Fatal(err)
	}
	return record.Revision
}

func retirementLatestHolder(record pendingIndexDeletion) time.Time {
	var latest time.Time
	for _, holder := range record.Holders {
		if holder.ObservedAt.After(latest) {
			latest = holder.ObservedAt
		}
	}
	return latest
}

func addRetirementSibling(t *testing.T, checkout string) string {
	t.Helper()
	sibling := filepath.Join(checkout, ".codegraph")
	for _, name := range legacyIndexNames {
		lifecycleWrite(t, filepath.Join(sibling, name), "sibling")
	}
	lifecycleWrite(t, filepath.Join(sibling, legacyLock), "")
	return sibling
}

// TestRetirementOwnersOfOneStoreLeaveAHeldIndexAlone checks ruling 209 items 1 to 3
// and recheck finding N1. A reader takes the index after it is queued and holds it
// for 60 polls. The workers of one store, one for each mount view, run one content
// check and change the queue revision once, for the one holder-state change. The
// close changes the revision once more, and the hour starts no later than the last
// poll that found the reader. One worker is the control.
func TestRetirementOwnersOfOneStoreLeaveAHeldIndexAlone(t *testing.T) {
	const polls = 60
	for _, views := range []int{1, 2} {
		t.Run(fmt.Sprintf("views=%d", views), func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			cli, calls := retirementUnknownCLI(t)
			c.CodeGraph = cli
			fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			queued := retirementRevision(t, pending)
			fake.Advance(time.Minute)
			reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
			defer reader.Close()
			status, warm, check := calls("status"), calls("warm"), calls("check")
			var log retirementSyncLog
			stops := make([]func(), views)
			for i := range views {
				stops[i] = startRetirementViewOwner(t, c, &log, fmt.Sprintf("view-%d", i))
			}
			awaitRetirementLog(t, "an owner finds the reader", &log, errLegacyBusy.Error())
			awaitRetirementAttemptEnd(t, pending)
			for range polls {
				stepRetirementOwners(t, fake, views, pending)
			}
			lastHeld := fake.Now()
			held := retirementRevision(t, pending)
			status, warm, check = calls("status")-status, calls("warm")-warm, calls("check")-check
			if status > 1 || warm > 1 || check != 0 || held-queued > 1 {
				t.Errorf("%d owners on one store ran status %d times, %d warm-ups and %d locked checks, and changed the queue revision %d times in %d polls while one reader held the index; want at most one status call, one warm-up and one revision change for the one holder-state change, and no locked check",
					views, status, warm, check, held-queued, polls)
			}
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			stepRetirementOwners(t, fake, views, pending)
			awaitRetirementState(t, "a locked check after the reader closes", func() (string, bool) {
				return log.String(), calls("check") != 0
			})
			for _, stop := range stops {
				stop()
			}
			if got := retirementRevision(t, pending) - held; got != 1 {
				t.Errorf("the reader's close changed the queue revision %d times, want once", got)
			}
			fake.Advance(lastHeld.Add(time.Hour).Sub(fake.Now()))
			var overdue bytes.Buffer
			collector := c
			collector.Log = &overdue
			if err := collector.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(overdue.String(), "still pending past its retirement deadline") {
				t.Errorf("the hour started after the last poll that found the reader at %s: %s", lastHeld.Format(time.RFC3339Nano), &overdue)
			}
			assertLegacyIndex(t, index, true)
		})
	}
}

// TestRetirementHolderTimeWriteIsNotAQueueEvent checks ruling 209 item 2: a queue
// write that changes only the stored holder time of an index, here an enqueue from
// another process that finds a reader again, is not a queue event for the worker. In
// the hold arm the worker holds the index and runs no content check. In the backoff
// arm the reader holds a sibling and the worker has retried the free index five
// times, so its backoff is longer than the writes take. The writes do not reset that
// backoff: at most the one retry that was already running or due runs during them.
func TestRetirementHolderTimeWriteIsNotAQueueEvent(t *testing.T) {
	for _, arm := range []string{"hold", "backoff"} {
		t.Run(arm, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("CODEGRAPH_DIR", "")
			c, checkout, index, _ := retireFixture(t)
			cli, calls := retirementUnknownCLI(t)
			c.CodeGraph = cli
			fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			held := index
			if arm == "backoff" {
				held = addRetirementSibling(t, checkout)
			}
			reader := lifecycleFlock(t, filepath.Join(held, legacyLock), unix.LOCK_SH)
			defer reader.Close()
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			var log retirementSyncLog
			stop := startRetirementOwner(t, c, &log)
			awaitRetirementLog(t, "the owner finds the reader", &log, errLegacyBusy.Error())
			awaitRetirementAttemptEnd(t, pending)
			allowed := 0
			if arm == "backoff" {
				base := calls("status")
				for steps := 0; calls("status")-base < 5; steps++ {
					if steps == 30 {
						t.Fatalf("premise: the owner retried the free index %d times in %d minutes", calls("status")-base, steps)
					}
					stepRetirementOwner(t, fake, retirementRetryBackoffLimit, pending)
				}
				allowed = 1
			}
			writer := c
			writer.CodeGraph = lifecycleCLI(t, `[ "$*" = 'status --json' ] || exit 11
printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
`)
			first, before := calls("status"), retirementRevision(t, pending)
			const writes = 8
			for range writes {
				stepRetirementOwner(t, fake, retirementPoll, pending)
				if err := writer.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
			}
			stepRetirementOwner(t, fake, retirementPoll, pending)
			stop()
			if got := retirementRevision(t, pending) - before; got < writes {
				t.Fatalf("premise: %d enqueues that found the reader changed the queue revision %d times", writes, got)
			}
			if got := calls("status") - first; got > allowed {
				t.Errorf("the owner ran status %d times in %d polls after %d queue writes that changed only a holder time, want at most %d", got, writes+1, writes, allowed)
			}
			assertLegacyIndex(t, index, true)
			assertLegacyIndex(t, held, true)
		})
	}
}

// TestRetirementServesAFreeIndexBesideAHeldSibling checks ruling 209 item 4 and
// recheck finding N2: holder state is kept for each index, so a free index whose
// sibling in the same receipt is held is retired by its own deadline once a
// checkout-worker slot is free, and the held sibling waits. The arm with no reader
// is the control.
func TestRetirementServesAFreeIndexBesideAHeldSibling(t *testing.T) {
	for _, siblingHeld := range []bool{false, true} {
		t.Run(fmt.Sprintf("sibling-held=%t", siblingHeld), func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("CODEGRAPH_DIR", "")
			c, checkout, index, _ := retireFixture(t)
			sibling := addRetirementSibling(t, checkout)
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("R209_CALLS", calls)
			c.CodeGraph = retirementStatusCLI(t, `
if [ "$*" = 'status --json' ]; then
  printf 'status\n' >> "$R209_CALLS"
  printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
  exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
case "$retirement_request" in
  *'"directory":".codegraph"'*) path="$LIFECYCLE_CHECKOUT/.codegraph" ;;
  *) path="$LIFECYCLE_INDEX_PATH" ;;
esac
printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"match"}\n' "$path"
`)
			fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			if siblingHeld {
				reader := lifecycleFlock(t, filepath.Join(sibling, legacyLock), unix.LOCK_SH)
				defer reader.Close()
			}
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			queued, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || len(queued.Removals)+len(queued.RetryTargets) != 2 {
				t.Fatalf("premise: the receipt does not name both indexes: %+v, %v", queued, err)
			}
			queue := filepath.Join(c.Root, pendingDeletions)
			var slots []*os.File
			for i := range retirementCheckoutWorkers {
				slot := filepath.Join(queue, fmt.Sprintf("collection-worker-%d.lock", i))
				lifecycleWrite(t, slot, "")
				slots = append(slots, lifecycleFlock(t, slot, unix.LOCK_EX))
			}
			statusCalls := func() int {
				body, err := os.ReadFile(calls)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return strings.Count(string(body), "status\n")
			}
			enqueued := statusCalls()
			var log retirementSyncLog
			stop := startRetirementOwner(t, c, &log)
			awaitRetirementState(t, "the owner's first attempt", func() (string, bool) {
				return log.String(), statusCalls() > enqueued || strings.Contains(log.String(), errLegacyBusy.Error())
			})
			awaitRetirementAttemptEnd(t, pending)
			db := filepath.Join(index, legacyDatabase)
			lifecycleExists(t, db, true)
			for _, slot := range slots {
				if err := slot.Close(); err != nil {
					t.Fatal(err)
				}
			}
			present := func() bool {
				_, err := os.Stat(db)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return err == nil
			}
			deadline := queued.QueuedAt.Add(time.Hour)
			for present() && fake.Now().Add(time.Minute).Before(deadline) {
				stepRetirementOwner(t, fake, time.Minute, pending)
			}
			stop()
			if present() {
				t.Errorf("the free index was still present at %s with free worker slots, before its own deadline %s, while its sibling was held=%t: %s",
					fake.Now().Format(time.RFC3339), deadline.Format(time.RFC3339), siblingHeld, log.String())
			}
			assertLegacyIndex(t, sibling, siblingHeld)
		})
	}
}

// TestRetirementReaderCloseStartsTheHourOfItsIndexAlone checks ruling 209 items 3
// and 4, ruling 198 items 1 and 2, and recheck finding N3. A reader holds one of the
// two indexes of a receipt, the fake clock moves on while the owner still finds the
// reader, and then the reader closes. The sibling keeps the hour of its queue time,
// and the closed index's hour starts at the owner's last observation of the reader.
func TestRetirementReaderCloseStartsTheHourOfItsIndexAlone(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("CODEGRAPH_DIR", "")
	c, checkout, index, _ := retireFixture(t)
	sibling := addRetirementSibling(t, checkout)
	cli, calls := retirementUnknownCLI(t)
	c.CodeGraph = cli
	queued := time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC)
	fake := clocktest.New(queued)
	c.retirementClock = fake
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	pending := retirePendingFile(c, checkout)
	if record, err := readJSONFile[pendingIndexDeletion](pending); err != nil || len(record.Removals) != 2 {
		t.Fatalf("premise: the receipt does not witness both indexes: %+v, %v", record, err)
	}
	fake.Advance(10 * time.Minute)
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	var log retirementSyncLog
	stop := startRetirementOwner(t, c, &log)
	awaitRetirementLog(t, "the owner finds the reader", &log, errLegacyBusy.Error())
	awaitRetirementAttemptEnd(t, pending)
	stepRetirementOwner(t, fake, 30*time.Second, pending)
	lastHeld := fake.Now()
	checks := calls("check")
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	stepRetirementOwner(t, fake, retirementPoll, pending)
	awaitRetirementState(t, "the owner's locked check after the close", func() (string, bool) {
		return log.String(), calls("check") > checks
	})
	stop()
	checkRetirementHour(t, c, fake, queued.Add(time.Hour))
	siblingReader := lifecycleFlock(t, filepath.Join(sibling, legacyLock), unix.LOCK_SH)
	defer siblingReader.Close()
	checkRetirementHour(t, c, fake, lastHeld.Add(time.Hour))
	assertLegacyIndex(t, index, true)
	assertLegacyIndex(t, sibling, true)
}

// TestRetirementOwnerNamesTheLockThatHoldsTheIndex checks that when a lock of an
// index is held at enqueue, the owner logs once which lock holds it, in the words of
// the full attempt, and writes nothing to the queue while the lock stays held.
func TestRetirementOwnerNamesTheLockThatHoldsTheIndex(t *testing.T) {
	for _, tc := range []struct {
		name      string
		entry     string
		operation int
	}{
		{"directory", "", unix.LOCK_SH},
		{"sidecar", legacyLock, unix.LOCK_SH},
		{"database", legacyDatabase, unix.LOCK_SH},
		{"writer", "", unix.LOCK_EX},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			cli, _ := retirementUnknownCLI(t)
			c.CodeGraph = cli
			fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
			c.retirementClock = fake
			want := fmt.Sprintf("retire-index %q: %v: canonical index directory %q", index, errLegacyBusy, index)
			if tc.entry != "" {
				want = fmt.Sprintf("retire-index %q: %v: %q", index, errLegacyBusy, tc.entry)
			}
			lifecycleFlock(t, filepath.Join(index, tc.entry), tc.operation)
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			before := retirementRevision(t, pending)
			var log retirementSyncLog
			stop := startRetirementOwner(t, c, &log)
			awaitRetirementLog(t, "the owner finds the holder", &log, errLegacyBusy.Error())
			awaitRetirementAttemptEnd(t, pending)
			const polls = 4
			for range polls {
				stepRetirementOwner(t, fake, retirementPoll, pending)
			}
			stop()
			body := log.String()
			if !strings.Contains(body, want+"\n") {
				t.Errorf("the owner's log does not name the held lock, want the line %q: %s", want, body)
			}
			if got := strings.Count(body, errLegacyBusy.Error()); got != 1 {
				t.Errorf("the owner logged the held state %d times in %d polls, want 1: %s", got, polls, body)
			}
			if got := retirementRevision(t, pending) - before; got != 0 {
				t.Errorf("the owner changed the queue revision %d times while the lock stayed held, want 0", got)
			}
		})
	}
}
