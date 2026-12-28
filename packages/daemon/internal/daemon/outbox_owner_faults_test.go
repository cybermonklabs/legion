//go:build legion_stagefault

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// ownerFaults points r at a faults file through OWNER_FAULTS_FILE, as the daemon reads it, and
// returns the setter that writes the file's whole fault list.
func ownerFaults(t *testing.T, r *outbox) func(faults ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "owner-faults")
	stagedOwnerFaults(r, []string{"OWNER_FAULTS_FILE=" + path})
	return func(faults ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(faults, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAFailedAgeReadLeavesBothGaugesUnchanged(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	setFaults := ownerFaults(t, r)
	const stamp = "owner_loop_last_run_timestamp_seconds"
	const age = "owner_outbox_oldest_overdue_seconds"
	const failures = "legion_outbox_overdue_age_read_failures_total"
	pauses := gaugePauseService(t, r, time.Now)
	pauseReads := 0
	r.refreshPause = func(ctx context.Context) error {
		pauseReads++
		return pauses.Refresh(ctx)
	}
	key := record.LaneKey{Issue: "LEGION-208", Lane: record.LaneLifecycle}
	lane := &outboxLane{key: key, wake: make(chan struct{}, 1)}
	r.running = true
	r.lanes = map[record.LaneKey]*outboxLane{key: lane}
	woke := func() bool {
		select {
		case <-lane.wake:
			return true
		default:
			return false
		}
	}
	samples := func(what string, wantFailures, wantStamp, wantAge float64) {
		t.Helper()
		if got := outboxSample(t, r, failures); got != wantFailures {
			t.Errorf("%s: age read failures = %g, want %g", what, got, wantFailures)
		}
		if got := outboxSample(t, r, stamp); got != wantStamp {
			t.Errorf("%s: last run = %g, want %g", what, got, wantStamp)
		}
		if got := outboxSample(t, r, age); got != wantAge {
			t.Errorf("%s: oldest overdue = %g seconds, want %g", what, got, wantAge)
		}
	}

	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 60)
	lastRun := outboxSample(t, r, stamp)
	samples("the baseline sweep", 0, lastRun, 60)
	woke()

	setFaults("block-outbox")
	*now = now.Add(time.Minute)
	reads := pauseReads
	blocked, stop := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	ran := r.sweep(blocked)
	stop()
	if ran {
		t.Fatal("the blocked sweep reported success")
	}
	if woken := woke(); pauseReads != reads || woken {
		t.Errorf("the blocked sweep read the pause %d times and woke the lane: %t; want neither", pauseReads-reads, woken)
	}
	samples("the blocked sweep", 0, lastRun, 60)

	setFaults("fail-outbox-age")
	*now = now.Add(time.Minute)
	reads = pauseReads
	if r.sweep(t.Context()) {
		t.Fatal("the failed age read still let the sweep report success")
	}
	if pauseReads-reads != 1 {
		t.Errorf("the age-faulted sweep read the pause %d times, want once", pauseReads-reads)
	}
	if !woke() {
		t.Errorf("the age-faulted sweep did not wake lane %v; want the lane read to answer before the age read fails", key)
	}
	samples("the age-faulted sweep", 1, lastRun, 60)

	setFaults()
	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 240)
	samples("the recovered sweep", 1, lastRun+180, 240)
	var unfinished bool
	if err := r.pool.QueryRow(t.Context(), `select exists(select from outbox where id = $1)`, id).Scan(&unfinished); err != nil {
		t.Fatal(err)
	}
	if !unfinished {
		t.Errorf("row %d finished before the recovered sweep; want the same row still unfinished", id)
	}
}
