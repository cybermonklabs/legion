package daemon

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const retainedRelistMsg = "admission: the issues of dropped retained listings are listed again"

type relistRig struct {
	t     *testing.T
	clock *clocktest.Fake
	w     *workflowRuntime
	logs  *syncBuffer
}

func newRelistRig(t *testing.T) relistRig {
	t.Helper()
	r := relistRig{t: t, clock: clocktest.New(owedPassStart), logs: &syncBuffer{}}
	relist := newRetainedRelist()
	relist.clock = r.clock
	r.w = &workflowRuntime{log: jsonLogger(r.logs), retainedRelist: relist, issueReconcileWake: make(chan struct{}, 1)}
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { r.w.relistDroppedListings(running); close(stopped) }()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the relist loop to return once its context ended", stopped) })
	return r
}

func (r relistRig) drop(keys ...string) {
	r.t.Helper()
	r.w.retainedRelist.dropped(keys)
	testwait.Eventually(r.t, "the relist loop to take the drop's wake", func() bool { return len(r.w.retainedRelist.moved) == 0 })
}

func (r relistRig) armedAt(what string, at time.Time) {
	r.t.Helper()
	if armed := r.clock.AwaitArmed(r.t, what, 1); !armed[0].Equal(at) {
		r.t.Fatalf("%s: the timer is armed %s after the start, want %s", what, armed[0].Sub(owedPassStart), at.Sub(owedPassStart))
	}
	if armed := r.clock.Armed(); len(armed) != 1 {
		r.t.Fatalf("%s: %d timers armed (%v), want the one", what, len(armed), armed)
	}
}

func (r relistRig) reconciled(what string, n int) []string {
	r.t.Helper()
	keys := testwait.Until(r.t, what, func() ([]string, bool) {
		r.w.issueReconcileMu.Lock()
		defer r.w.issueReconcileMu.Unlock()
		keys := slices.Sorted(maps.Keys(r.w.issueReconcileOwed.issues))
		if len(keys) < n {
			return nil, false
		}
		r.w.issueReconcileOwed = issueReconcileOwed{}
		return keys, true
	})
	testwait.Receive(r.t, what+": the wake of the issue reconcile", r.w.issueReconcileWake)
	return keys
}

func (r relistRig) unarmed(what string) {
	r.t.Helper()
	testwait.Until(r.t, what+" (no timer armed)", func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 0
	})
}

// TestADroppedListingsIssueIsListedAgainFiveMinutesAfterEachDropAndNoSooner: admission drops LEGION-7's retained
// listing. The issue reconcile reads LEGION-7 again five minutes later, not before, and the timer is gone. The listing
// that read queues fails six more owed passes, 12 s, and is dropped again: the next read comes five minutes after that
// drop. A listing that keeps failing gets one read per drop, five minutes after that drop where no read is pending,
// with one line per read (INFRA-9179).
func TestADroppedListingsIssueIsListedAgainFiveMinutesAfterEachDropAndNoSooner(t *testing.T) {
	t.Parallel()
	r := newRelistRig(t)
	r.drop("LEGION-7")
	r.armedAt("the timer after the first drop", owedPassStart.Add(5*time.Minute))
	r.clock.Set(owedPassStart.Add(5 * time.Minute))
	if keys := r.reconciled("the read five minutes after the first drop", 1); !slices.Equal(keys, []string{"LEGION-7"}) {
		t.Fatalf("five minutes after the drop the issue reconcile was asked to read %v, want LEGION-7", keys)
	}
	r.unarmed("the timer once the read was asked")
	second := owedPassStart.Add(5*time.Minute + 12*time.Second)
	r.clock.Set(second)
	r.drop("LEGION-7")
	r.armedAt("the timer after the second drop", second.Add(5*time.Minute))
	r.clock.Set(second.Add(5 * time.Minute))
	if keys := r.reconciled("the read five minutes after the second drop", 1); !slices.Equal(keys, []string{"LEGION-7"}) {
		t.Fatalf("five minutes after the second drop the issue reconcile was asked to read %v, want LEGION-7", keys)
	}
	r.unarmed("the timer once the second read was asked")
	lines := linesOf(t, r.logs, retainedRelistMsg)
	if len(lines) != 2 {
		t.Fatalf("the loop wrote %d lines %q, want one per read: %s", len(lines), retainedRelistMsg, r.logs.String())
	}
	for _, line := range lines {
		if line["level"] != "INFO" || line["after"] != float64(5*time.Minute) {
			t.Fatalf("a read's line is %v, want INFO naming the five-minute wait: %s", line, r.logs.String())
		}
	}
}

// TestASecondDropWhileAReadIsPendingJoinsItAndArmsNoSecondTimer: LEGION-7's listing is dropped, and a minute later
// LEGION-8's. The second drop moves no deadline and arms no second timer: one read of both issues comes five minutes
// after the first drop, with one line (INFRA-9179).
func TestASecondDropWhileAReadIsPendingJoinsItAndArmsNoSecondTimer(t *testing.T) {
	t.Parallel()
	r := newRelistRig(t)
	r.drop("LEGION-7")
	r.armedAt("the timer after the first drop", owedPassStart.Add(5*time.Minute))
	r.clock.Set(owedPassStart.Add(time.Minute))
	r.drop("LEGION-8")
	r.armedAt("the timer after the second drop", owedPassStart.Add(5*time.Minute))
	r.clock.Set(owedPassStart.Add(5 * time.Minute))
	if keys := r.reconciled("the one read of both drops", 2); !slices.Equal(keys, []string{"LEGION-7", "LEGION-8"}) {
		t.Fatalf("five minutes after the first drop the issue reconcile was asked to read %v, want LEGION-7 and LEGION-8", keys)
	}
	r.unarmed("the timer once the read was asked")
	lines := linesOf(t, r.logs, retainedRelistMsg)
	if len(lines) != 1 {
		t.Fatalf("the loop wrote %d lines %q, want one for the one read: %s", len(lines), retainedRelistMsg, r.logs.String())
	}
	if issues, _ := lines[0]["issues"].([]any); len(issues) != 2 || issues[0] != "LEGION-7" || issues[1] != "LEGION-8" {
		t.Fatalf("the read's line names %v, want LEGION-7 and LEGION-8", lines[0]["issues"])
	}
}

// TestARelistDueWhenTheDaemonStopsAsksForNoRead: LEGION-7's read is due when the daemon's context ends, before the
// relist loop waits. The loop returns, asks the issue reconcile for no read and writes no line. The case runs 64 times:
// where a due timer could win the wait over the ended context, one run would ask for the read (INFRA-9179).
func TestARelistDueWhenTheDaemonStopsAsksForNoRead(t *testing.T) {
	t.Parallel()
	for run := range 64 {
		clock := clocktest.New(owedPassStart)
		relist := newRetainedRelist()
		relist.clock = clock
		logs := &syncBuffer{}
		w := &workflowRuntime{log: jsonLogger(logs), retainedRelist: relist, issueReconcileWake: make(chan struct{}, 1)}
		relist.dropped([]string{"LEGION-7"})
		clock.Set(owedPassStart.Add(5 * time.Minute))
		ended, stop := context.WithCancel(context.Background())
		stop()
		w.relistDroppedListings(ended)
		if keys := slices.Sorted(maps.Keys(w.issueReconcileOwed.issues)); len(keys) != 0 || len(w.issueReconcileWake) != 0 {
			t.Fatalf("run %d: the loop asked the issue reconcile to read %v after the daemon's context ended; want no read", run, keys)
		}
		if lines := linesOf(t, logs, retainedRelistMsg); len(lines) != 0 {
			t.Fatalf("run %d: the loop wrote %d lines %q after the daemon's context ended; want none", run, len(lines), retainedRelistMsg)
		}
	}
}
