package daemon

import (
	"context"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFlowTimerAtDeliveredAgeOut(t *testing.T) {
	t.Parallel()
	const project, key = "FP", "FP-1"
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {FlowTargetHours: map[string]*big.Rat{liveRepo: big.NewRat(48, 1)}}}
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: flowAgeTestClock{clock}}
	r.boot()
	r.move(1, "todo", 2)
	r.waitSlot(key)
	fixture := loadFlowEnvelopes(t)
	r.seedFlowRepository("FP-77", liveRepo)
	r.publishPull(fixture, "pr-1-opened", true)
	r.publishPull(fixture, "pr-1-closed", true)
	run := r.runID(key)
	// Finish the worker before advancing a day. Its registration watchdog would otherwise
	// attempt to relaunch the deliberately unregistered worker in this fixture.
	r.move(1, "done", 20)
	r.waitStatus(key, "done")
	var deliveredAt time.Time
	if err := r.st.Pool().QueryRow(t.Context(), `select delivered_at from flow_runs where project=$1 and issue=$2`, project, key).Scan(&deliveredAt); err != nil {
		t.Fatalf("delivery before age-out: got %v (%v), want one delivered run", deliveredAt, err)
	}
	deadline := deliveredAt.Add(24 * time.Hour)
	testwait.Until(t, "the daemon to arm an admission pass at the delivery's deadline", func() ([]time.Time, bool) {
		timers := clock.Armed()
		return timers, slices.ContainsFunc(timers, deadline.Equal)
	})
	clock.Set(deadline.Add(-time.Nanosecond))
	wakes := func() int {
		t.Helper()
		var n int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source='flow-deadline'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := wakes(); got != 0 {
		t.Fatalf("before age-out: got %d deadline passes, want 0", got)
	}
	r.wantDelivered("before age-out", run)
	clock.Set(deadline)
	testwait.Until(t, "the timer alone to commit the admission pass at age-out", func() (int, bool) {
		got := wakes()
		return got, got == 1
	})
	r.wantDelivered("at age-out")
	wantFlowTargetReading(t, r.state(), liveRepo, 48, 1)
}

type flowAgeTestClock struct{ *clocktest.Fake }

// Worker launch retries take no fake time, as in waveClock.Sleep. A timer callback
// cannot wait for the clock to move while Set waits for that callback to return.
func (c flowAgeTestClock) Sleep(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

func (c flowAgeTestClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.Fake.AfterFunc(d, f)
}

func (c flowAgeTestClock) At(at time.Time, f func()) supervise.Cancel {
	return c.AfterFunc(at.Sub(c.Now()), f)
}
