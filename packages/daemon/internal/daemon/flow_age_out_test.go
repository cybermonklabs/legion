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

func TestFlowAgeOutTimerArmsAtTheDeliveryDeadline(t *testing.T) {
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

func TestFlowAgeOutPassRetriesAfterAFailedApply(t *testing.T) {
	t.Parallel()
	const project, key = "FP", "FP-1"
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {FlowTargetHours: map[string]*big.Rat{liveRepo: big.NewRat(48, 1)}}}
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	ticks := make(chan time.Time)
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: flowAgeTestClock{clock}, ticks: ticks}
	r.boot()
	r.move(1, "todo", 2)
	r.waitSlot(key)
	fixture := loadFlowEnvelopes(t)
	r.seedFlowRepository("FP-77", liveRepo)
	r.publishPull(fixture, "pr-1-opened", true)
	r.publishPull(fixture, "pr-1-closed", true)
	run := r.runID(key)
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
	if _, err := r.st.Pool().Exec(t.Context(), `create sequence flow_test_deadline_tries;
		create function flow_test_fail_first_deadline() returns trigger language plpgsql as $$
		begin
			if new.source = 'flow-deadline' and nextval('flow_test_deadline_tries') = 1 then
				raise exception 'planted failure of the first age-out pass';
			end if;
			return new;
		end $$;
		create trigger flow_test_fail_first_deadline before insert on processed_events
			for each row execute function flow_test_fail_first_deadline()`); err != nil {
		t.Fatalf("plant the failure of the first age-out pass: %v", err)
	}
	wakes := func() int {
		t.Helper()
		var n int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source='flow-deadline'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	r.wantDelivered("before age-out", run)
	clock.Set(deadline)
	testwait.Until(t, "the first age-out pass to fail", func() (bool, bool) {
		var tried bool
		if err := r.st.Pool().QueryRow(t.Context(), `select is_called from flow_test_deadline_tries`).Scan(&tried); err != nil {
			t.Fatal(err)
		}
		return tried, tried
	})
	if got := wakes(); got != 0 {
		t.Fatalf("after the planted failure: got %d committed deadline passes, want 0", got)
	}
	retry := deadline.Add(flowDeadlineRetry)
	testwait.Until(t, "the daemon to arm a retry of the failed age-out pass", func() ([]time.Time, bool) {
		timers := clock.Armed()
		return timers, slices.ContainsFunc(timers, retry.Equal)
	})
	ticked := controllerTicks(t, r.st.Pool())
	for i := range 2 {
		select {
		case ticks <- deadline.Add(time.Duration(i+1) * time.Second):
		case <-testwait.Context(t).Done():
			t.Fatal("the controller loop never received a tick between the failed age-out pass and its retry")
		}
	}
	testwait.Until(t, "the two controller ticks to commit before the retry", func() (int, bool) {
		got := controllerTicks(t, r.st.Pool())
		return got, got >= ticked+2
	})
	if got := wakes(); got != 0 {
		t.Fatalf("after the ticks: got %d committed deadline passes, want 0", got)
	}
	clock.Set(retry)
	testwait.Until(t, "the retried age-out pass to commit after the ticks", func() (int, bool) {
		got := wakes()
		return got, got == 1
	})
	r.wantDelivered("after the retried age-out")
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
