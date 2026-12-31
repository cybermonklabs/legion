package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
