package daemon

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	logs := &syncBuffer{}
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: flowAgeTestClock{clock}, logs: logs}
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
	testwait.Until(t, fmt.Sprintf("the daemon to arm an admission pass at the delivery's deadline %s (the last read is every armed timer)",
		deadline.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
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
	deadlinePasses := func() []map[string]any {
		t.Helper()
		return slices.DeleteFunc(loggedMessages(t, logs.String(), "admission: pass"), func(line map[string]any) bool {
			return line["fact"] != "intake.FlowDeadline"
		})
	}
	if got, passes := wakes(), deadlinePasses(); got != 0 || len(passes) != 0 {
		t.Fatalf("before age-out: got %d deadline facts and admission passes %v, want none", got, passes)
	}
	r.wantDelivered("before age-out", run)
	clock.Set(deadline)
	testwait.Until(t, "the timer alone to commit the admission pass at age-out", func() (int, bool) {
		got := wakes()
		return got, got == 1
	})
	testwait.Until(t, fmt.Sprintf("the admission pass of the FlowDeadline fact at %s to run in the live daemon (log line admission: pass with fact intake.FlowDeadline)",
		deadline.Format(time.RFC3339Nano)), func() ([]map[string]any, bool) {
		passes := deadlinePasses()
		return passes, len(passes) == 1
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

// A controller tick at an age-out deadline D, before D's late timer has run its
// callback, reports no wake, so the wake stays at D: nothing stops D's timer, its
// callback runs, and D gets its own admission pass.
func TestFlowAgeOutLateTimerSurvivesATickAtItsDeadline(t *testing.T) {
	t.Parallel()
	const project = "FP"
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {FlowTargetHours: map[string]*big.Rat{liveRepo: big.NewRat(48, 1)}}}
	clock := clocktest.New(time.Now().UTC().Truncate(time.Second))
	late := &lateFlowClock{flowAgeTestClock: flowAgeTestClock{clock}}
	ticks := make(chan time.Time)
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: late, ticks: ticks}
	r.boot()
	fixture := loadFlowEnvelopes(t)
	deliver := func(n int) time.Time {
		t.Helper()
		key, pr := project+"-"+strconv.Itoa(n), "pr-"+strconv.Itoa(n)
		r.publishPull(fixture, pr+"-opened", true)
		r.publishPull(fixture, pr+"-closed", true)
		r.move(n, "done", 20)
		r.waitStatus(key, "done")
		var deliveredAt time.Time
		if err := r.st.Pool().QueryRow(t.Context(), `select delivered_at from flow_runs where project=$1 and issue=$2`, project, key).Scan(&deliveredAt); err != nil {
			t.Fatalf("delivery of %s: got %v (%v), want one delivered run", key, deliveredAt, err)
		}
		return deliveredAt.Add(24 * time.Hour)
	}
	r.move(1, "todo", 2)
	r.waitSlot(project + "-1")
	r.seedFlowRepository("FP-77", liveRepo)
	deadline := deliver(1)
	clock.Advance(time.Minute)
	r.move(2, "todo", 2)
	r.waitSlot(project + "-2")
	later := deliver(2)
	if !later.After(deadline) {
		t.Fatalf("age-out deadlines: got %s for the second delivery, want after the first's %s", later, deadline)
	}
	testwait.Until(t, "the daemon to arm an admission pass at the first delivery's deadline", func() ([]time.Time, bool) {
		timers := clock.Armed()
		return timers, slices.ContainsFunc(timers, deadline.Equal)
	})
	passes := func() []string {
		t.Helper()
		var ids []string
		if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(array_agg(event_id order by event_id), '{}')
			from processed_events where source='flow-deadline'`).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	late.park(deadline)
	clock.Set(deadline)
	if got := passes(); len(got) != 0 {
		t.Fatalf("before the tick: got deadline passes %v, want none", got)
	}
	ticked := controllerTicks(t, r.st.Pool())
	for _, at := range []time.Time{deadline, deadline.Add(time.Nanosecond)} {
		select {
		case ticks <- at:
		case <-testwait.Context(t).Done():
			t.Fatalf("the controller loop never received the tick at %s", at)
		}
	}
	testwait.Until(t, "the two ticks at the age-out deadline to commit", func() (int, bool) {
		got := controllerTicks(t, r.st.Pool())
		return got, got >= ticked+2
	})
	late.runParked(t)
	suffix := ":" + strconv.FormatInt(deadline.UnixNano(), 10)
	testwait.Until(t, "one committed admission pass, for the first delivery's age-out, after the ticks at its deadline", func() ([]string, bool) {
		got := passes()
		return got, len(got) == 1 && strings.HasSuffix(got[0], suffix)
	})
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

type lateFlowClock struct {
	flowAgeTestClock
	mu     sync.Mutex
	late   time.Time
	parked *lateFlowTimer
}

type lateFlowTimer struct {
	clock            *lateFlowClock
	fake             supervise.Cancel
	f                func()
	started, stopped bool
}

func (c *lateFlowClock) At(at time.Time, f func()) supervise.Cancel {
	timer := &lateFlowTimer{clock: c, f: f}
	timer.fake = c.flowAgeTestClock.At(at, func() {
		c.mu.Lock()
		if c.parked != nil || !at.Equal(c.late) {
			c.mu.Unlock()
			f()
			return
		}
		c.parked = timer
		c.mu.Unlock()
	})
	return timer
}

func (c *lateFlowClock) park(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.late = at
}

func (c *lateFlowClock) runParked(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	timer := c.parked
	if timer == nil {
		c.mu.Unlock()
		t.Fatalf("no timer callback was parked at %s", c.late)
	}
	run := !timer.stopped
	timer.started = true
	c.mu.Unlock()
	if run {
		testwait.Returns(t, "the parked timer callback of the age-out deadline to return", timer.f)
	}
}

func (l *lateFlowTimer) Stop() bool {
	c := l.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.parked != l {
		return l.fake.Stop()
	}
	if l.started || l.stopped {
		return false
	}
	l.stopped = true
	return true
}
