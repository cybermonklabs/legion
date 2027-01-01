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
	c.Log = log
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.RunRetirementOwner(ctx, "fixture", nil) }()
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
// record, and an owner that starts after the close takes the hour from it.
func TestRetirementRestartStartsTheHourFromTheStoredHolderTime(t *testing.T) {
	c, checkout, index, _ := retireFixture(t)
	cli, calls := retirementUnknownCLI(t)
	c.CodeGraph = cli
	fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
	c.retirementClock = fake
	reader := lifecycleFlock(t, filepath.Join(index, legacyLock), unix.LOCK_SH)
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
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
// control for a holder that stays open: the deletion waits, no hour runs, and the
// pending record keeps the owner's latest observation of the reader.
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
	var log retirementSyncLog
	stop := startRetirementOwner(t, c, &log)
	awaitRetirementLog(t, "the owner finds the reader", &log, errLegacyBusy.Error())
	for range 70 {
		stepRetirementOwner(t, fake, time.Minute)
	}
	stop()
	record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
	if err != nil || !record.HolderObservedAt.Equal(fake.Now()) {
		t.Fatalf("the pending record does not hold the last observation of the reader at %s: %+v, %v", fake.Now().Format(time.RFC3339), record, err)
	}
	for _, line := range []string{"past its retirement deadline", "deadline at risk"} {
		if strings.Contains(log.String(), line) {
			t.Fatalf("the owner reported %q while the reader stayed: %s", line, log.String())
		}
	}
	if got := calls("check"); got != 0 {
		t.Fatalf("the owner ran %d locked checks while the reader stayed", got)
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
