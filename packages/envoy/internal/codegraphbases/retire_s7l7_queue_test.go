package codegraphbases

import (
	"bytes"
	"os"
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
