package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// The workflow core is swept on the entry sweep's tick (tickEntrySweep, sweepCore), so a work point
// waits for its owner notice no longer than that tick's period after it falls due: the period a
// daemon with no override ticks at (entrySweepPeriod) is within the smallest work limit of the
// composed step's default limits (coredaemon.DefaultLimits).
func TestTheEntrySweepsTickSweepsTheCoreWithinTheSmallestWorkLimit(t *testing.T) {
	t.Parallel()
	limits := coredaemon.DefaultLimits()
	smallest := time.Duration(min(limits.WorkStart, limits.WorkDeliver, limits.WorkNotice)) * time.Millisecond
	if got := entrySweepPeriod(0); got <= 0 || got > smallest {
		t.Fatalf("the entry sweep's period with no override = %s, want more than zero and at most the smallest work limit %s: a due work point would wait longer for its sweep",
			got, smallest)
	}
}

// movingCoreRunner is a workflow core runner whose next due time the test sets, and which counts
// its sweeps on swept.
type movingCoreRunner struct {
	mu    sync.Mutex
	next  time.Duration
	swept chan struct{}
}

func (r *movingCoreRunner) NextDue(context.Context) (time.Duration, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next, true, nil
}

func (r *movingCoreRunner) Sweep(context.Context) (int, error) {
	r.swept <- struct{}{}
	return 1, nil
}

func (r *movingCoreRunner) set(next time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next = next
}

// The core's timer (wakeAtCorePoints) is armed for the runner's next due time and re-armed when an
// apply commits (rearmCore, which coreRunner's OnApplied calls): an apply that keeps a point earlier
// than the one the timer is armed for has it swept at that point, not at the later one. The
// control, in the same shape, is the same earlier point with no re-arm: the timer stays armed an
// hour out and sweeps nothing. Both timers stop with their daemon.
func TestTheCoreTimerIsReArmedForAnEarlierPointAnApplyKeeps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rearm  bool
		swept  bool
		within time.Duration
	}{
		{name: "re-armed after the apply", rearm: true, swept: true, within: 10 * time.Second},
		{name: "control: no re-arm", rearm: false, swept: false, within: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &workflowRuntime{coreRearm: make(chan struct{}, 1), log: quietLogger()}
			runner := &movingCoreRunner{next: time.Hour, swept: make(chan struct{}, 8)}
			ctx, stop := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { w.wakeAtCorePointsOf(ctx, runner); close(done) }()
			t.Cleanup(func() {
				stop()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Error("the core's timer still ran ten seconds after its daemon stopped")
				}
			})

			// The apply keeps a point due in 50ms, earlier than the hour the timer is armed for.
			time.Sleep(50 * time.Millisecond)
			runner.set(50 * time.Millisecond)
			if tc.rearm {
				w.rearmCore()
			}
			select {
			case <-runner.swept:
				if !tc.swept {
					t.Fatal("the timer swept with no re-arm: it was not armed an hour out, so this control cannot tell a re-arm from none")
				}
			case <-time.After(tc.within):
				if tc.swept {
					t.Fatalf("no sweep within %s of an apply that kept a point due in 50ms: the timer was not re-armed for it", tc.within)
				}
			}
		})
	}
}
