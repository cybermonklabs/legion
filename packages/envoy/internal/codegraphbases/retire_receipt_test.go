package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
			eligible := time.Date(2000, 1, 2, 3, 0, 0, 0, time.UTC)
			fake := clocktest.New(eligible)
			c.retirementClock = fake
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var logs bytes.Buffer
			const want = "still pending past its retirement deadline 2000-01-02T04:00:00Z"
			pending := retirePendingFile(c, checkout)
			advanced := false
			c.Log = retirementDeadlineLog(func(body []byte) (int, error) {
				if path == "owner" {
					if bytes.Contains(body, []byte(want)) {
						stop()
					} else if !advanced {
						if record, err := readJSONFile[pendingIndexDeletion](pending); err == nil && !record.Deadline.IsZero() {
							fake.Advance(time.Hour + time.Second)
							advanced = true
						}
					}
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
				} else if err := c.RunRetirementOwner(ctx, "deadline-control", nil); err != nil {
					t.Fatal(err)
				}
			}
			record, err := readJSONFile[pendingIndexDeletion](pending)
			if err != nil || !record.EligibleAt.Equal(eligible) || !record.Deadline.Equal(eligible.Add(time.Hour)) {
				t.Fatalf("expected the original one-hour deadline: got %+v, %v", record, err)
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

// TestRetirementDeadlineStartsAtTheLastClose checks spec line 667: a deletion's
// deadline is one hour after the last close of the index, and one hour after the
// first eligible observation for an index already closed when the queue was
// activated. A read-write SQLite close removes the -wal and -shm files, so the
// index directory's modification time is that close. The activation record ties
// the queue's filesystem time to the retirement clock. The index directory times
// are in 2100, after the change time of every entry that the test leaves alone.
func TestRetirementDeadlineStartsAtTheLastClose(t *testing.T) {
	retirementClock := func(hour, minute int) time.Time {
		return time.Date(2000, time.January, 2, hour, minute, 0, 0, time.UTC)
	}
	filesystem := func(hour, minute int) time.Time {
		return time.Date(2100, time.January, 2, hour, minute, 0, 0, time.UTC)
	}
	const activated = `{"activatedAt":"2000-01-02T01:00:00Z","filesystemTime":"2100-01-02T01:00:00Z"}`
	activate := func(t *testing.T, c Consumer, record string) {
		t.Helper()
		lifecycleWrite(t, filepath.Join(c.Root, pendingDeletions, "activation.json"), record+"\n")
	}
	closeIndex := func(t *testing.T, index string, readOnly bool, at time.Time) {
		t.Helper()
		if !readOnly {
			for _, suffix := range []string{"-wal", "-shm"} {
				if err := os.Remove(filepath.Join(index, legacyDatabase+suffix)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := os.Chtimes(index, at, at); err != nil {
			t.Fatal(err)
		}
	}
	checkReceipt := func(t *testing.T, pending, eligible, deadline string) {
		t.Helper()
		record, err := readJSONFile[pendingIndexDeletion](pending)
		if err != nil {
			t.Fatal(err)
		}
		if got := record.EligibleAt.UTC().Format(time.RFC3339); got != eligible {
			t.Errorf("first eligibility = %s, want %s", got, eligible)
		}
		if got := record.Deadline.UTC().Format(time.RFC3339); got != deadline {
			t.Errorf("deadline = %s, want %s", got, deadline)
		}
	}
	for _, tc := range []struct {
		name, activation string
		readOnly         bool
		closed           time.Time
		deadline         string
	}{
		{"read-write close after activation", activated, false, filesystem(3, 0), "2000-01-02T04:00:00Z"},
		{"read-write close before activation", activated, false, filesystem(0, 30), "2000-01-02T05:30:00Z"},
		{"read-only close after activation", activated, true, filesystem(3, 0), "2000-01-02T05:30:00Z"},
		{"read-write close after an unreadable activation", `{"activatedAt":"2000-01-02T01:00:00Z"}`, false, filesystem(3, 0), "2000-01-02T05:30:00Z"},
	} {
		t.Run("enqueue after a "+tc.name, func(t *testing.T) {
			c, checkout, index, _ := retireFixture(t)
			fake := clocktest.New(retirementClock(1, 0))
			c.retirementClock = fake
			activate(t, c, tc.activation)
			closeIndex(t, index, tc.readOnly, tc.closed)
			fake.Advance(3*time.Hour + 30*time.Minute)
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			checkReceipt(t, retirePendingFile(c, checkout), "2000-01-02T04:30:00Z", tc.deadline)
			lifecycleExists(t, filepath.Join(index, legacyDatabase), true)
		})
	}
	t.Run("owner after a read-write close that followed the enqueue", func(t *testing.T) {
		c, checkout, index, _ := retireFixture(t)
		fake := clocktest.New(retirementClock(1, 0))
		c.retirementClock = fake
		activate(t, c, activated)
		reader := lifecycleFlock(t, index, unix.LOCK_SH)
		if err := c.QueueRetirement(t.Context(), checkout); err != nil {
			t.Fatal(err)
		}
		pending := retirePendingFile(c, checkout)
		if record, err := readJSONFile[pendingIndexDeletion](pending); err != nil || !record.EligibleAt.IsZero() || !record.Deadline.IsZero() {
			t.Fatalf("premise: the receipt queued under a reader has a deadline: %+v, %v", record, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		closeIndex(t, index, false, filesystem(3, 0))
		fake.Advance(2*time.Hour + 15*time.Minute)
		c.CodeGraph = lifecycleCLI(t, `
if [ "$1" = retirement-verifier ]; then
	[ "$*" = 'retirement-verifier --native-root-fd 3' ] && [ "/proc/$$/fd/3" -ef "$LIFECYCLE_CHECKOUT" ] || exit 12
	while IFS= read -r request; do
		printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"unknown"}\n' "$LIFECYCLE_INDEX_PATH"
	done
else
	[ "$PWD" = "$LIFECYCLE_CHECKOUT" ] && [ "$*" = 'status --json' ] || exit 11
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
fi
`)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan error, 1)
		go func() { done <- c.RunRetirementOwner(ctx, "fixture", nil) }()
		awaitRetirementState(t, "the owner starts the deadline", func() (string, bool) {
			record, err := readJSONFile[pendingIndexDeletion](pending)
			return fmt.Sprintf("deadline %s, %v", record.Deadline, err), err == nil && !record.Deadline.IsZero()
		})
		stop()
		if err := awaitRetirementPass(t, "the owner to stop", done); err != nil {
			t.Fatal(err)
		}
		checkReceipt(t, pending, "2000-01-02T03:15:00Z", "2000-01-02T04:00:00Z")
		lifecycleExists(t, filepath.Join(index, legacyDatabase), true)
	})
}

// TestRetirementQueueRecordsItsActivationOnce checks that the first retirement
// entry point records when the design was activated, on the retirement clock and
// on the queue's filesystem clock, and that later entry points keep that record.
func TestRetirementQueueRecordsItsActivationOnce(t *testing.T) {
	c, checkout, _, _ := retireFixture(t)
	fake := clocktest.New(time.Date(2000, time.January, 2, 1, 0, 0, 0, time.UTC))
	c.retirementClock = fake
	if err := c.QueueRetirement(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.Root, pendingDeletions, "activation.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		ActivatedAt    time.Time `json:"activatedAt"`
		FilesystemTime time.Time `json:"filesystemTime"`
	}
	if err := json.Unmarshal(first, &record); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := record.ActivatedAt.UTC().Format(time.RFC3339); got != "2000-01-02T01:00:00Z" {
		t.Errorf("activation on the retirement clock = %s, want 2000-01-02T01:00:00Z", got)
	}
	if record.FilesystemTime.IsZero() || record.FilesystemTime.After(info.ModTime()) {
		t.Errorf("activation on the filesystem clock = %s, want the record's creation, no later than its write at %s", record.FilesystemTime, info.ModTime())
	}
	fake.Advance(time.Hour)
	if err := c.GC(t.Context(), strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if err := c.RunRetirementOwner(stopped, "fixture", nil); err != nil {
		t.Fatal(err)
	}
	if again, err := os.ReadFile(path); err != nil || !bytes.Equal(again, first) {
		t.Fatalf("a later entry point rewrote the activation record:\nbefore: %s\nafter: %s (%v)", first, again, err)
	}
}
