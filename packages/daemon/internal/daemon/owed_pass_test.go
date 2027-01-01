package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var owedPassStart = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

type owedPassApply struct {
	at      time.Time
	eventID string
	fact    intake.OwedPass
}

type owedPassRig struct {
	t       *testing.T
	clock   *clocktest.Fake
	timer   *owedPassTimer
	logs    *syncBuffer
	applied chan owedPassApply
	stop    context.CancelFunc
	stopped chan struct{}
	ended   sync.Once

	mu      sync.Mutex
	applies []owedPassApply
	answer  func(n int, apply owedPassApply) (intake.Result, error)
}

func newOwedPassRig(t *testing.T, boot string) *owedPassRig {
	t.Helper()
	r := &owedPassRig{t: t, clock: clocktest.New(owedPassStart), timer: newOwedPassTimer(), logs: &syncBuffer{},
		applied: make(chan owedPassApply, 16), stopped: make(chan struct{})}
	r.timer.clock, r.timer.apply = r.clock, r.apply
	w := &workflowRuntime{dispatchProject: "LEGION", bootID: boot, log: jsonLogger(r.logs), owedPasses: r.timer}
	running, stop := context.WithCancel(context.Background())
	r.stop = stop
	go func() { w.wakeForOwedPasses(running); close(r.stopped) }()
	t.Cleanup(r.end)
	return r
}

func (r *owedPassRig) end() {
	r.ended.Do(func() {
		r.stop()
		testwait.Receive(r.t, "the owed pass's loop to return once its context ended", r.stopped)
	})
}

func (r *owedPassRig) answerWith(answer func(n int, apply owedPassApply) (intake.Result, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func (r *owedPassRig) apply(_ context.Context, eventID string, fact intake.OwedPass) (intake.Result, error) {
	apply := owedPassApply{at: r.clock.Now(), eventID: eventID, fact: fact}
	r.mu.Lock()
	r.applies = append(r.applies, apply)
	n, answer := len(r.applies), r.answer
	r.mu.Unlock()
	if answer == nil {
		answer = func(_ int, apply owedPassApply) (intake.Result, error) { return r.ran(apply) }
	}
	result, err := answer(n, apply)
	r.applied <- apply
	return result, err
}

func (r *owedPassRig) ran(apply owedPassApply) (intake.Result, error) {
	r.timer.Passed(admit.PassReport{Fact: "intake.OwedPass", Owed: true, Began: apply.at, Ended: r.clock.Now(), Paid: r.countOf(apply.eventID)})
	return intake.Result{}, nil
}

func (r *owedPassRig) countOf(eventID string) uint64 {
	parts := strings.Split(eventID, ":")
	if len(parts) != 5 || parts[0] != "owed-pass" {
		r.t.Errorf("the owed pass's event id %q is not owed-pass:<project>:<boot>:<count>:<end>", eventID)
		return 0
	}
	count, err := strconv.ParseUint(parts[3], 10, 64)
	if err != nil {
		r.t.Errorf("the owed pass's event id %q names no count: %v", eventID, err)
	}
	return count
}

func (r *owedPassRig) owe(owed uint64) { r.timer.Owe(owed) }

func (r *owedPassRig) passed(fact string, took time.Duration, paid uint64) admit.PassReport {
	now := r.clock.Now()
	report := admit.PassReport{Fact: fact, Began: now.Add(-took), Ended: now, Paid: paid}
	r.timer.Passed(report)
	return report
}

func (r *owedPassRig) next(what string) owedPassApply {
	r.t.Helper()
	return testwait.Receive(r.t, what, r.applied)
}

func (r *owedPassRig) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.applies)
}

func (r *owedPassRig) armedAt(what string, at time.Time) {
	r.t.Helper()
	testwait.Until(r.t, what+fmt.Sprintf(" (the timer armed for %s alone)", at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(at)
	})
}

func (r *owedPassRig) unarmed(what string) {
	r.t.Helper()
	testwait.Until(r.t, what+" (no timer armed)", func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 0
	})
}

func (r *owedPassRig) quiet() {
	r.t.Helper()
	for range 2 {
		r.timer.wake()
		testwait.Eventually(r.t, "the owed pass's loop to take its wake", func() bool { return len(r.timer.moved) == 0 })
	}
}

func (r *owedPassRig) appliedAt(what string, at time.Time, since admit.PassReport) owedPassApply {
	r.t.Helper()
	r.armedAt(what, at)
	r.clock.Set(at)
	apply := r.next(what)
	if !apply.at.Equal(at) {
		r.t.Fatalf("%s: applied at %s, want at %s", what, apply.at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	if !apply.fact.Since.Equal(since.Began) {
		r.t.Fatalf("%s: the fact names Since %s, want the start %s of the %s pass the rest ran from", what,
			apply.fact.Since.Format(time.RFC3339Nano), since.Began.Format(time.RFC3339Nano), since.Fact)
	}
	return apply
}

func wantEventID(t *testing.T, apply owedPassApply, boot string, count uint64, end time.Time) {
	t.Helper()
	if want := fmt.Sprintf("owed-pass:LEGION:%s:%d:%d", boot, count, end.UnixNano()); apply.eventID != want {
		t.Fatalf("the owed pass's event id is %q, want %q", apply.eventID, want)
	}
}

func TestTheOwedPassTimer(t *testing.T) {
	t.Parallel()
	const tick = "intake.ControllerTick"

	t.Run("1: with nothing owed, an hour passes and nothing applies", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 500*time.Millisecond, 0)
		r.clock.Advance(time.Hour)
		r.quiet()
		r.end()
		if n := r.count(); n != 0 {
			t.Fatalf("the loop applied %d owed passes with none owed, want none", n)
		}
	})

	t.Run("2: an owe long after the last pass ended applies at once", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 500*time.Millisecond, 0)
		r.clock.Advance(time.Hour)
		r.owe(1)
		apply := r.next("the owed pass an owe after an hour's quiet applies")
		if !apply.at.Equal(owedPassStart.Add(time.Hour)) {
			t.Fatalf("applied at %s, want at once, at %s", apply.at, owedPassStart.Add(time.Hour))
		}
		if !apply.fact.Since.Equal(last.Began) {
			t.Fatalf("the fact names Since %s, want the last pass's start %s", apply.fact.Since, last.Began)
		}
		wantEventID(t, apply, "boot-a", 1, owedPassStart)
	})

	t.Run("3: an owe 0.1 s after a pass of 0.5 s ended applies 2 s after that end, not before", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 500*time.Millisecond, 0)
		r.clock.Advance(100 * time.Millisecond)
		r.owe(1)
		r.appliedAt("the owed pass after the 2 s floor", owedPassStart.Add(owedPassRest), last)
	})

	t.Run("4: an owe 0.1 s after a pass of 3 s ended applies 6 s after that end, twice the pass, not before", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 3*time.Second, 0)
		r.clock.Advance(100 * time.Millisecond)
		r.owe(1)
		r.appliedAt("the owed pass after a rest twice the last pass", owedPassStart.Add(6*time.Second), last)
	})

	t.Run("5: a failed apply stays owed, warns at its first failure, applies again after a rest that doubles for each failure in a row, and logs its recovery", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n <= 2 {
				return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
			}
			return r.ran(apply)
		})
		r.owe(1)
		first := r.next("the first apply, which fails")
		second := r.appliedAt("the apply 2 s, the rest, after the first failure", first.at.Add(2*time.Second), last)
		if armed := r.clock.AwaitArmed(t, "the timer after the second failure", 1); !armed[0].Equal(second.at.Add(4 * time.Second)) {
			t.Fatalf("after the second failure the timer is armed %s after it, want 4 s, twice the rest", armed[0].Sub(second.at))
		}
		third := r.appliedAt("the apply 4 s, twice the rest, after the second failure", second.at.Add(4*time.Second), last)
		if first.eventID != second.eventID || second.eventID != third.eventID {
			t.Fatalf("the applies of one owed count went under event ids %q, %q and %q, want one", first.eventID, second.eventID, third.eventID)
		}
		r.quiet()
		r.unarmed("the timer once the third apply paid the count")
		r.clock.Advance(time.Hour)
		r.end()
		if n := r.count(); n != 3 {
			t.Fatalf("the loop applied %d times, want two failures and the apply that paid", n)
		}
		warned := linesOf(t, r.logs, loadOwedFailedMsg)
		if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["failures"] != float64(1) || warned[0]["error"] != "the database refused apply 1" {
			t.Fatalf("the loop wrote %d lines %q, want one warning at the first failure, naming its error: %s", len(warned), loadOwedFailedMsg, r.logs.String())
		}
		recovered := linesOf(t, r.logs, owedPassRecoveredMsg)
		if len(recovered) != 1 || recovered[0]["level"] != "INFO" || recovered[0]["failures"] != float64(2) || recovered[0]["by"] != "the owed pass" {
			t.Fatalf("the loop wrote %d lines %q, want one, naming the two failures in a row before the owed pass's apply that paid: %s", len(recovered), owedPassRecoveredMsg, r.logs.String())
		}
	})

	t.Run("6: an apply answered as a duplicate is paid once its late hook reports, and applied no second time", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				return intake.Result{Duplicate: true}, nil
			}
			return r.ran(apply)
		})
		r.owe(1)
		duplicate := r.next("the apply answered as a duplicate")
		r.clock.Advance(5 * time.Second)
		if n := r.count(); n != 1 {
			t.Fatalf("the loop applied %d times before the duplicate's pass reported, want the one apply", n)
		}
		late := admit.PassReport{Fact: "intake.OwedPass", Owed: true, Began: duplicate.at, Ended: r.clock.Now(), Paid: 1}
		r.timer.Passed(late)
		r.owe(2)
		next := r.appliedAt("the owed pass of the next owe", late.Ended.Add(2*late.Ended.Sub(late.Began)), late)
		wantEventID(t, next, "boot-a", 2, late.Ended)
	})

	t.Run("7: an owe whose hook runs after the pass that paid the count before it owes one more pass after the rest", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.owe(1)
		first := r.next("the owed pass of count 1")
		paidAt := r.clock.Now()
		r.owe(2)
		second := r.appliedAt("the owed pass of count 2", paidAt.Add(owedPassRest), admit.PassReport{Fact: "intake.OwedPass", Began: first.at})
		wantEventID(t, first, "boot-a", 1, owedPassStart)
		wantEventID(t, second, "boot-a", 2, paidAt)
	})

	t.Run("8: an owed pass the project's pause stops pays the count, and nothing applies until a fact owes again", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.owe(1)
		paused := r.next("the owed pass the pause stops")
		r.clock.Advance(time.Hour)
		r.quiet()
		if n := r.count(); n != 1 {
			t.Fatalf("the loop applied %d times with the count paid, want the one", n)
		}
		r.owe(2)
		next := r.next("the owed pass of the next owe, an hour later")
		if !next.at.Equal(paused.at.Add(time.Hour)) {
			t.Fatalf("the next owe applied at %s, want at once, at %s", next.at, paused.at.Add(time.Hour))
		}
		wantEventID(t, next, "boot-a", 2, paused.at)
	})

	t.Run("9: a listed fact's pass while the timer rests pays the count it read, and the rest runs from its end", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 500*time.Millisecond, 0)
		r.clock.Advance(100 * time.Millisecond)
		r.owe(1)
		r.armedAt("the owed pass after the floor", owedPassStart.Add(owedPassRest))
		r.clock.Advance(400 * time.Millisecond)
		listed := r.passed(tick, 100*time.Millisecond, 1)
		r.unarmed("the timer once the tick paid the count")
		r.clock.Advance(100 * time.Millisecond)
		r.owe(2)
		apply := r.appliedAt("the owed pass after the rest from the tick's end", listed.Ended.Add(owedPassRest), listed)
		wantEventID(t, apply, "boot-a", 2, listed.Ended)
	})

	t.Run("10: a catch-up release with no fact after it owes the pass, which applies after the rest and pays it", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 500*time.Millisecond, 0)
		r.clock.Advance(200 * time.Millisecond)
		admission := admit.New(nil, nil, 1, "LEGION", quietLogger())
		admission.UseOwedPassTimer(r.timer)
		admission.ReleaseCatchUp("LEGION-7")
		if owed, paid, _ := admission.OwedPasses(); owed != 1 || paid != 0 {
			t.Fatalf("admission owes %d passes and paid %d after the release, want 1 owed and none paid", owed, paid)
		}
		apply := r.appliedAt("the owed pass of the release", owedPassStart.Add(owedPassRest), last)
		wantEventID(t, apply, "boot-a", 1, owedPassStart)
		r.quiet()
		r.unarmed("the timer once the owed pass paid the release's count")
		r.clock.Advance(time.Hour)
		r.end()
		if n := r.count(); n != 1 {
			t.Fatalf("the loop applied %d times, want the release's one owed pass", n)
		}
	})

	t.Run("11: once the context ends the loop returns and applies nothing more", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(100 * time.Millisecond)
		r.owe(1)
		r.armedAt("the owed pass after the floor", owedPassStart.Add(owedPassRest))
		r.end()
		if armed := r.clock.Armed(); len(armed) != 0 {
			t.Fatalf("the loop left its timer armed for %v after it returned", armed)
		}
		r.clock.Advance(time.Hour)
		if n := r.count(); n != 0 {
			t.Fatalf("the loop applied %d times after its context ended, want none", n)
		}
	})

	t.Run("12: two boots' owed passes of count 1 have event ids of their own", func(t *testing.T) {
		t.Parallel()
		a, b := newOwedPassRig(t, "boot-a"), newOwedPassRig(t, "boot-b")
		for _, r := range []*owedPassRig{a, b} {
			r.passed(tick, 0, 0)
			r.clock.Advance(time.Hour)
			r.owe(1)
		}
		first, second := a.next("boot-a's owed pass"), b.next("boot-b's owed pass")
		wantEventID(t, first, "boot-a", 1, owedPassStart)
		wantEventID(t, second, "boot-b", 1, owedPassStart)
	})

	t.Run("13: a rank read's pass that commits before the owed fact takes the lock moves the rest to its end, under another event id", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		first := r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		var rank admit.PassReport
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n > 1 {
				return r.ran(apply)
			}
			r.clock.Advance(100 * time.Millisecond)
			rank = r.passed("intake.RankDecisionRead", 50*time.Millisecond, 1)
			r.owe(2)
			return intake.Result{}, nil
		})
		r.owe(1)
		stale := r.next("the owed fact the rank read's pass came before")
		if !stale.fact.Since.Equal(first.Began) {
			t.Fatalf("the first owed fact names Since %s, want the tick's start %s", stale.fact.Since, first.Began)
		}
		next := r.appliedAt("the owed pass after the rest from the rank read's end", rank.Ended.Add(owedPassRest), rank)
		if next.eventID == stale.eventID {
			t.Fatalf("the owed pass after the rank read went under the event id %q of the fact before it", next.eventID)
		}
		wantEventID(t, stale, "boot-a", 1, owedPassStart)
		wantEventID(t, next, "boot-a", 2, rank.Ended)
	})

	t.Run("14: an owed pass of 2.3 s alone rests 4.6 s from its end, twice its duration, before the next owed pass", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				r.clock.Advance(2300 * time.Millisecond)
			}
			return r.ran(apply)
		})
		r.owe(1)
		first := r.next("the owed pass of 2.3 s")
		paidAt := first.at.Add(2300 * time.Millisecond)
		r.owe(2)
		next := r.appliedAt("the owed pass 4.6 s after the first one's end", paidAt.Add(4600*time.Millisecond),
			admit.PassReport{Fact: "intake.OwedPass", Began: first.at})
		wantEventID(t, next, "boot-a", 2, paidAt)
	})

	t.Run("15: after an owed pass of 2.1 s, a rank read's pass of 2.5 s begun within its rest moves the next owed pass to 9.2 s after the rank read's end, twice their sum", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				r.clock.Advance(2100 * time.Millisecond)
			}
			return r.ran(apply)
		})
		r.owe(1)
		first := r.next("the owed pass of 2.1 s")
		paidAt := first.at.Add(2100 * time.Millisecond)
		r.owe(2)
		r.armedAt("the next owed pass 4.2 s after the first one's end", paidAt.Add(4200*time.Millisecond))
		r.clock.Advance(3500 * time.Millisecond)
		rank := r.passed("intake.RankDecisionRead", 2500*time.Millisecond, 2)
		r.unarmed("the timer once the rank read paid the count")
		r.owe(3)
		next := r.appliedAt("the owed pass 9.2 s after the rank read's end", rank.Ended.Add(9200*time.Millisecond), rank)
		wantEventID(t, next, "boot-a", 3, rank.Ended)
	})

	t.Run("16: a pass of 0.5 s rests the 2 s floor, and a pass begun within that floor counts in its cycle", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 500*time.Millisecond, 0)
		r.clock.Advance(100 * time.Millisecond)
		r.owe(1)
		r.armedAt("the owed pass after the 2 s floor, not twice the 0.5 s pass", owedPassStart.Add(owedPassRest))
		r.clock.Advance(1700 * time.Millisecond)
		listed := r.passed(tick, 600*time.Millisecond, 1)
		r.unarmed("the timer once the tick paid the count")
		r.owe(2)
		apply := r.appliedAt("the owed pass 2.2 s after the second tick's end, twice the cycle's 1.1 s", listed.Ended.Add(2200*time.Millisecond), listed)
		wantEventID(t, apply, "boot-a", 2, listed.Ended)
	})

	t.Run("17: after a quiet longer than the rest an owe applies at once, and the passes before the quiet count for nothing", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 3*time.Second, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				r.clock.Advance(1500 * time.Millisecond)
			}
			return r.ran(apply)
		})
		r.owe(1)
		first := r.next("the owed pass an owe after an hour's quiet applies")
		if !first.at.Equal(owedPassStart.Add(time.Hour)) {
			t.Fatalf("applied at %s, want at once, at %s", first.at, owedPassStart.Add(time.Hour))
		}
		paidAt := first.at.Add(1500 * time.Millisecond)
		r.owe(2)
		next := r.appliedAt("the owed pass 3 s after the first one's end", paidAt.Add(3*time.Second),
			admit.PassReport{Fact: "intake.OwedPass", Began: first.at})
		wantEventID(t, next, "boot-a", 2, paidAt)
	})

	t.Run("18: a pass whose own hook reports late, after a later pass's report, counts once where an owed pass bounded its end", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		began := r.clock.Now()
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n > 1 {
				return r.ran(apply)
			}
			r.timer.Passed(admit.PassReport{Fact: "intake.RankDecisionRead", Began: began, Ended: apply.at})
			return intake.Result{}, nil
		})
		r.clock.Advance(1500 * time.Millisecond)
		r.owe(1)
		r.next("the owed fact that bounds the rank read's pass")
		r.armedAt("the owed pass 3 s after the bound, twice the bounded pass", began.Add(4500*time.Millisecond))
		r.clock.Advance(time.Second)
		listed := r.passed(tick, 500*time.Millisecond, 1)
		r.unarmed("the timer once the tick paid the count")
		r.clock.Advance(500 * time.Millisecond)
		r.timer.Passed(admit.PassReport{Fact: "intake.RankDecisionRead", Began: began, Ended: r.clock.Now()})
		r.owe(2)
		next := r.appliedAt("the owed pass 4 s after the tick's end, twice the cycle's 2 s", listed.Ended.Add(4*time.Second), listed)
		wantEventID(t, next, "boot-a", 2, listed.Ended)
	})

	t.Run("19: an owed pass whose apply takes 3 s and fails is applied again 6 s after the failure, twice its work, not after the 2 s floor", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				r.clock.Advance(3 * time.Second)
				return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
			}
			return r.ran(apply)
		})
		r.owe(1)
		failed := r.next("the apply that takes 3 s and fails")
		retryAt := failed.at.Add(3 * time.Second).Add(6 * time.Second)
		r.quiet()
		if armed := r.clock.Armed(); len(armed) != 1 || !armed[0].Equal(retryAt) {
			t.Fatalf("after the failed apply the timer is armed for %v, want %s alone: 6 s after the failure, twice the failed pass's 3 s, not the 2 s floor",
				armed, retryAt.Format(time.RFC3339Nano))
		}
		retry := r.appliedAt("the apply 6 s after the failure", retryAt, last)
		wantEventID(t, failed, "boot-a", 1, owedPassStart)
		wantEventID(t, retry, "boot-a", 1, owedPassStart)
	})

	t.Run("20: an owed pass whose apply takes 3 s and fails with its commit's outcome unknown adds nothing to the rest, since that pass reports itself once it settles", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		last := r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				r.clock.Advance(3 * time.Second)
				return intake.Result{}, fmt.Errorf("apply %d: %w", n, pg.ErrCommitOutcomeUnknown)
			}
			return r.ran(apply)
		})
		r.owe(1)
		failed := r.next("the apply that takes 3 s and fails with its commit's outcome unknown")
		retryAt := failed.at.Add(3 * time.Second).Add(owedPassRest)
		r.quiet()
		if armed := r.clock.Armed(); len(armed) != 1 || !armed[0].Equal(retryAt) {
			t.Fatalf("after the apply whose commit's outcome is unknown the timer is armed for %v, want %s alone: the 2 s floor after the failure, the rest the cycle held before it, since that pass reports itself once it settles",
				armed, retryAt.Format(time.RFC3339Nano))
		}
		retry := r.appliedAt("the apply 2 s after the failure", retryAt, last)
		wantEventID(t, failed, "boot-a", 1, owedPassStart)
		wantEventID(t, retry, "boot-a", 1, owedPassStart)
	})
}

func TestFailedPassAndRecoveryBothCountInNextRest(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n == 1 {
			r.clock.Advance(3 * time.Second)
			return intake.Result{}, fmt.Errorf("rolled back")
		}
		return r.ran(apply)
	})
	r.owe(1)
	failed := r.next("the failed pass")
	r.armedAt("retry after the failure", failed.at.Add(9*time.Second))
	r.clock.Advance(2 * time.Second)
	listed := r.passed("admit.Recover", time.Second, 1)
	r.unarmed("recovery paid the first owe")
	r.clock.Advance(100 * time.Millisecond)
	r.owe(2)
	next := r.appliedAt("the pass after both durations", failed.at.Add(13*time.Second), listed)
	wantEventID(t, next, "boot-a", 2, listed.Ended)
}

// TestAnOwedPassThatKeepsFailingWaitsADoublingRestUpToFiveMinutes counts the tries of an owed pass whose apply fails
// each time, as a transition outside a fact's settle failed 4,586 times in 90 s (INFRA-9179). Each try waits the rest,
// 2 s here, doubled for each failure in a row before it, up to five minutes, and the loop keeps trying every five
// minutes while the pass stays owed. In the first ten minutes that is nine tries, not one each rest. Its log holds one
// warning at the first failure, one error once the wait reaches five minutes, and one line when a try applies again.
func TestAnOwedPassThatKeepsFailingWaitsADoublingRestUpToFiveMinutes(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	var applies atomic.Bool
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if applies.Load() {
			return r.ran(apply)
		}
		return intake.Result{}, fmt.Errorf("apply engine transition for LEGION-2: try %d", n)
	})
	r.owe(1)
	first := r.next("the first try, which fails")
	tries := []time.Duration{0}
	for {
		at := r.clock.AwaitArmed(t, "the timer of the next try", 1)[0]
		if at.Sub(first.at) > 10*time.Minute {
			break
		}
		r.clock.Set(at)
		tries = append(tries, r.next("a try in the first ten minutes").at.Sub(first.at))
	}
	want := []time.Duration{0, 2 * time.Second, 6 * time.Second, 14 * time.Second, 30 * time.Second, 62 * time.Second,
		126 * time.Second, 254 * time.Second, 510 * time.Second}
	if !slices.Equal(tries, want) {
		t.Fatalf("%d tries in the first ten minutes, at %v after the first; want %d, at %v: the rest of 2 s, doubled for each failure in a row",
			len(tries), tries, len(want), want)
	}
	tenth := r.appliedAt("the tenth try, five minutes after the ninth", first.at.Add(810*time.Second), last)
	applies.Store(true)
	r.appliedAt("the eleventh try, five minutes after the tenth, which applies", tenth.at.Add(5*time.Minute), last)
	r.quiet()
	r.unarmed("the timer once the eleventh try paid the count")
	r.end()
	if n := r.count(); n != 11 {
		t.Fatalf("the loop tried %d times, want ten failures and the try that paid", n)
	}
	warned := linesOf(t, r.logs, loadOwedFailedMsg)
	if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["failures"] != float64(1) {
		t.Fatalf("the loop wrote %d lines %q, want one warning, at the first failure: %s", len(warned), loadOwedFailedMsg, r.logs.String())
	}
	capped := linesOf(t, r.logs, owedPassCappedMsg)
	if len(capped) != 1 || capped[0]["level"] != "ERROR" || capped[0]["failures"] != float64(9) || capped[0]["error"] != "apply engine transition for LEGION-2: try 9" ||
		capped[0]["every"] != float64(5*time.Minute) {
		t.Fatalf("the loop wrote %d lines %q, want one error, once the ninth failure in a row made the wait five minutes: %s", len(capped), owedPassCappedMsg, r.logs.String())
	}
	recovered := linesOf(t, r.logs, owedPassRecoveredMsg)
	if len(recovered) != 1 || recovered[0]["level"] != "INFO" || recovered[0]["failures"] != float64(10) || recovered[0]["by"] != "the owed pass" {
		t.Fatalf("the loop wrote %d lines %q, want one, naming the ten failures in a row before the owed pass's try that paid: %s", len(recovered), owedPassRecoveredMsg, r.logs.String())
	}
}

// TestAnOwedPassWhoseRestIsOverFiveMinutesRetriesAfterFiveMinutes: an owed pass whose apply takes 3 min and fails
// rests twice that, 6 min, longer than five minutes. Its retry waits five minutes from the failure, not the rest: the
// interval between retries is at most five minutes (INFRA-3570 R39). The error line that the wait reached its longest
// comes at the first failure and names five minutes.
func TestAnOwedPassWhoseRestIsOverFiveMinutesRetriesAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n == 1 {
			r.clock.Advance(3 * time.Minute)
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		return r.ran(apply)
	})
	r.owe(1)
	failed := r.next("the apply that takes 3 min and fails")
	retryAt := failed.at.Add(3 * time.Minute).Add(5 * time.Minute)
	r.armedAt("the retry five minutes after the failure, though the failed pass's rest is 6 min", retryAt)
	capped := linesOf(t, r.logs, owedPassCappedMsg)
	if len(capped) != 1 || capped[0]["level"] != "ERROR" || capped[0]["failures"] != float64(1) || capped[0]["every"] != float64(5*time.Minute) {
		t.Fatalf("the loop wrote %d lines %q (%v), want one error naming one failure and the wait of five minutes: %s", len(capped), owedPassCappedMsg, capped, r.logs.String())
	}
	r.appliedAt("the retry five minutes after the failure", retryAt, last)
}

// TestAnOwedPassWhoseCountAnotherPassPaysEndsItsFailuresThere: an owed pass fails three times in a row, and then a rank
// read's pass pays the count it failed on before its next try. Its failures end there: the loop writes the one line that
// ends them, naming the other pass, and the next owe rests the rest from that pass's end, not the wait of a fourth
// failure in a row (INFRA-9179: the loop stopped with no line and kept its failures for the next owe).
func TestAnOwedPassWhoseCountAnotherPassPaysEndsItsFailuresThere(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n <= 3 {
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		return r.ran(apply)
	})
	r.owe(1)
	first := r.next("the first apply, which fails")
	second := r.appliedAt("the apply 2 s, the rest, after the first failure", first.at.Add(2*time.Second), last)
	third := r.appliedAt("the apply 4 s, twice the rest, after the second failure", second.at.Add(4*time.Second), last)
	r.armedAt("the try 8 s after the third failure", third.at.Add(8*time.Second))
	r.clock.Set(third.at.Add(time.Second))
	paid := r.passed("admit.Recover", 0, 1)
	r.quiet()
	r.unarmed("the timer once the rank read's pass paid the count")
	ended := linesOf(t, r.logs, owedPassRecoveredMsg)
	if len(ended) != 1 || ended[0]["level"] != "INFO" || ended[0]["failures"] != float64(3) || ended[0]["by"] != "another pass" {
		t.Fatalf("the loop wrote %d lines %q once another pass paid the count, want one, naming the three failures in a row and the other pass: %s",
			len(ended), owedPassRecoveredMsg, r.logs.String())
	}
	r.owe(2)
	if armed := r.clock.AwaitArmed(t, "the timer of the next owe", 1); !armed[0].Equal(paid.Ended.Add(2 * time.Second)) {
		t.Fatalf("the next owe is armed %s after the pass that paid the count, want 2 s, the rest: the failures ended when that pass paid",
			armed[0].Sub(paid.Ended))
	}
	r.appliedAt("the next owe's apply, the rest after the pass that paid", paid.Ended.Add(2*time.Second), paid)
	r.quiet()
	r.unarmed("the timer once the next owe's apply paid it")
	r.end()
	if n := r.count(); n != 4 {
		t.Fatalf("the loop applied %d times, want three failures and the apply that paid the next owe", n)
	}
	if lines := linesOf(t, r.logs, owedPassRecoveredMsg); len(lines) != 1 {
		t.Fatalf("the loop wrote %d lines %q, want the one when the other pass paid: the apply of the next owe followed no failure: %s",
			len(lines), owedPassRecoveredMsg, r.logs.String())
	}
	if lines := linesOf(t, r.logs, loadOwedFailedMsg); len(lines) != 1 {
		t.Fatalf("the loop wrote %d lines %q, want one warning, at the first failure: %s", len(lines), loadOwedFailedMsg, r.logs.String())
	}
	if lines := linesOf(t, r.logs, owedPassCappedMsg); len(lines) != 0 {
		t.Fatalf("the loop wrote %d lines %q, want none: no wait reached five minutes: %s", len(lines), owedPassCappedMsg, r.logs.String())
	}
}

// TestAnOwedPassWhoseCountAnotherPassPaysWhileATryOfANewerCountRunsEndsItsFailuresThere: the owed pass fails on count
// 1, count 2 is owed, and while the try of count 2 runs, a rank read's pass pays count 1. That try fails too. The
// failures on count 1 end there, with the line that names the other pass, and the failure on count 2 starts a new run
// of one failure: its warning names one failure, and its retry waits the rest, 2 s, not twice that.
func TestAnOwedPassWhoseCountAnotherPassPaysWhileATryOfANewerCountRunsEndsItsFailuresThere(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	paid := make(chan admit.PassReport, 1)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		switch n {
		case 1:
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		case 2:
			paid <- r.passed("admit.Recover", 0, 1)
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		return r.ran(apply)
	})
	r.owe(1)
	first := r.next("the try of count 1, which fails")
	r.owe(2)
	second := r.appliedAt("the try of count 2, the rest after the first failure", first.at.Add(2*time.Second), last)
	if count := r.countOf(second.eventID); count != 2 {
		t.Fatalf("the second try pays count %d, want 2", count)
	}
	rank := testwait.Receive(t, "the rank read's pass that paid count 1", paid)
	r.armedAt("the retry of count 2, the rest after its failure", second.at.Add(2*time.Second))
	ended := linesOf(t, r.logs, owedPassRecoveredMsg)
	if len(ended) != 1 || ended[0]["failures"] != float64(1) || ended[0]["by"] != "another pass" {
		t.Fatalf("the loop wrote %d lines %q once another pass paid count 1 during the next try, want one, naming the one failure and the other pass: %s",
			len(ended), owedPassRecoveredMsg, r.logs.String())
	}
	warned := linesOf(t, r.logs, loadOwedFailedMsg)
	if len(warned) != 2 || warned[0]["failures"] != float64(1) || warned[1]["failures"] != float64(1) {
		t.Fatalf("the loop wrote %d lines %q (%v), want one warning at the first failure of each run: %s", len(warned), loadOwedFailedMsg, warned, r.logs.String())
	}
	r.appliedAt("the retry of count 2, which applies", second.at.Add(2*time.Second), rank)
	r.quiet()
	r.unarmed("the timer once the retry paid count 2")
	r.end()
	if lines := linesOf(t, r.logs, owedPassRecoveredMsg); len(lines) != 2 || lines[1]["failures"] != float64(1) || lines[1]["by"] != "the owed pass" {
		t.Fatalf("the loop wrote %d lines %q, want the second to name the one failure of count 2 and the owed pass: %s", len(lines), owedPassRecoveredMsg, r.logs.String())
	}
}

// TestAnOwedPassWhoseCountAnotherPassPaysWhileATryOfANewerCountAppliesNamesTheOtherPass: the owed pass fails on count
// 1, count 2 is owed, and while the try of count 2 runs, a rank read's pass pays count 1; then that try applies. The
// failures on count 1 end with one line, and it names the rank read's pass, which paid count 1 first.
func TestAnOwedPassWhoseCountAnotherPassPaysWhileATryOfANewerCountAppliesNamesTheOtherPass(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n == 1 {
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		r.passed("admit.Recover", 0, 1)
		return r.ran(apply)
	})
	r.owe(1)
	first := r.next("the try of count 1, which fails")
	r.owe(2)
	r.appliedAt("the try of count 2, the rest after the first failure, which applies", first.at.Add(2*time.Second), last)
	r.quiet()
	r.unarmed("the timer once the try of count 2 paid it")
	r.end()
	ended := linesOf(t, r.logs, owedPassRecoveredMsg)
	if len(ended) != 1 || ended[0]["failures"] != float64(1) || ended[0]["by"] != "another pass" {
		t.Fatalf("the loop wrote %d lines %q (%v), want one, naming the one failure and the rank read's pass that paid count 1 first: %s",
			len(ended), owedPassRecoveredMsg, ended, r.logs.String())
	}
}

// TestAnOwedPassWhoseRetryPaysItsCountBeforeAnotherPassPaysANewerOneNamesTheOwedPass: the owed pass fails on count 1,
// and its retry applies and pays count 1. Before the retry returns, count 2 is owed and a rank read's pass pays through
// count 2. The failures end with one line, and it names the owed pass, which paid count 1 first.
func TestAnOwedPassWhoseRetryPaysItsCountBeforeAnotherPassPaysANewerOneNamesTheOwedPass(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n == 1 {
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		result, err := r.ran(apply)
		r.owe(2)
		r.passed("admit.Recover", 0, 2)
		return result, err
	})
	r.owe(1)
	first := r.next("the try of count 1, which fails")
	r.appliedAt("the retry of count 1, the rest after the failure, which applies", first.at.Add(2*time.Second), last)
	r.quiet()
	r.unarmed("the timer once the rank read's pass paid count 2")
	r.end()
	ended := linesOf(t, r.logs, owedPassRecoveredMsg)
	if len(ended) != 1 || ended[0]["failures"] != float64(1) || ended[0]["by"] != "the owed pass" {
		t.Fatalf("the loop wrote %d lines %q (%v), want one, naming the one failure and the owed pass, which paid count 1 before the rank read's pass: %s",
			len(ended), owedPassRecoveredMsg, ended, r.logs.String())
	}
}

// TestAnOwedPassWhoseTryFailsAfterAnotherPassPaidItsCountStartsNoNewFailures: the owed pass's try of count 1 takes
// 3 min and fails, so its rest is 6 min and its wait five minutes, and count 2 is owed. While the try of count 2 runs,
// a rank read's pass pays through count 2; then that try fails too. Nothing stays owed: the failures on count 1 end
// with the one line that names the other pass, and the loop writes no second warning, no second line that the wait
// reached its cap, and arms no retry.
func TestAnOwedPassWhoseTryFailsAfterAnotherPassPaidItsCountStartsNoNewFailures(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	last := r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	paid := make(chan admit.PassReport, 1)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		switch n {
		case 1:
			r.clock.Advance(3 * time.Minute)
		case 2:
			paid <- r.passed("admit.Recover", 0, 2)
		default:
			return r.ran(apply)
		}
		return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
	})
	r.owe(1)
	first := r.next("the try of count 1, which takes 3 min and fails")
	r.owe(2)
	second := r.appliedAt("the try of count 2, five minutes after the first failure", first.at.Add(8*time.Minute), last)
	if count := r.countOf(second.eventID); count != 2 {
		t.Fatalf("the second try pays count %d, want 2", count)
	}
	testwait.Receive(t, "the rank read's pass that paid through count 2", paid)
	r.quiet()
	r.unarmed("the timer once the rank read's pass paid through the count the failed try was for")
	r.end()
	if n := r.count(); n != 2 {
		t.Fatalf("the loop applied %d times, want the two tries that failed", n)
	}
	ended := linesOf(t, r.logs, owedPassRecoveredMsg)
	if len(ended) != 1 || ended[0]["failures"] != float64(1) || ended[0]["by"] != "another pass" {
		t.Fatalf("the loop wrote %d lines %q (%v), want one, naming the one failure on count 1 and the other pass: %s",
			len(ended), owedPassRecoveredMsg, ended, r.logs.String())
	}
	if warned := linesOf(t, r.logs, loadOwedFailedMsg); len(warned) != 1 {
		t.Fatalf("the loop wrote %d lines %q (%v), want the one at the failure on count 1: count 2 was paid when its try failed: %s",
			len(warned), loadOwedFailedMsg, warned, r.logs.String())
	}
	if capped := linesOf(t, r.logs, owedPassCappedMsg); len(capped) != 1 {
		t.Fatalf("the loop wrote %d lines %q (%v), want the one at the failure on count 1: count 2 was paid when its try failed: %s",
			len(capped), owedPassCappedMsg, capped, r.logs.String())
	}
}

// TestAnOwedPassRetriesAtItsBackoffThoughAnotherPassEndsAfterItsFailure: the owed pass fails, and 1 s later a pass of
// another fact that pays nothing the owed pass failed on ends. The retry still comes the rest, 2 s, after the failure:
// the wait after a failure is the rest doubled for each failure in a row before it, counted from the failure.
func TestAnOwedPassRetriesAtItsBackoffThoughAnotherPassEndsAfterItsFailure(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n == 1 {
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		return r.ran(apply)
	})
	r.owe(1)
	first := r.next("the try of count 1, which fails")
	r.armedAt("the retry, the rest after the failure", first.at.Add(2*time.Second))
	r.clock.Advance(time.Second)
	other := r.passed("intake.ControllerTick", 0, 0)
	r.quiet()
	r.appliedAt("the retry 2 s after the failure, though another pass ended 1 s after it", first.at.Add(2*time.Second), other)
	r.quiet()
	r.unarmed("the timer once the retry paid the count")
	r.end()
	if lines := linesOf(t, r.logs, owedPassRecoveredMsg); len(lines) != 1 || lines[0]["by"] != "the owed pass" {
		t.Fatalf("the loop wrote %d lines %q, want one naming the owed pass: the other pass paid nothing it failed on: %s", len(lines), owedPassRecoveredMsg, r.logs.String())
	}
}

// TestAnOwedPassKeepsItsRetryWhenAPassThatPaysNothingMakesTheRestLonger: the owed pass fails, and 1.5 s later a pass
// of another fact that began after the failure, took 1.4 s and pays nothing ends; that pass makes the measured rest
// 2.8 s. The retry still comes 2 s after the failure, the wait the failure set, and no line says the wait reached its
// cap.
func TestAnOwedPassKeepsItsRetryWhenAPassThatPaysNothingMakesTheRestLonger(t *testing.T) {
	t.Parallel()
	r := newOwedPassRig(t, "boot-a")
	r.passed("intake.ControllerTick", 0, 0)
	r.clock.Advance(time.Hour)
	r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
		if n == 1 {
			return intake.Result{}, fmt.Errorf("the database refused apply %d", n)
		}
		return r.ran(apply)
	})
	r.owe(1)
	first := r.next("the try of count 1, which fails")
	r.armedAt("the retry, the rest after the failure", first.at.Add(2*time.Second))
	r.clock.Advance(1500 * time.Millisecond)
	other := r.passed("intake.ControllerTick", 1400*time.Millisecond, 0)
	if due, _ := r.timer.due(); due.rest != 2800*time.Millisecond {
		t.Fatalf("the rest after a pass of 1.4 s that began 0.1 s after the failure is %s, want 2.8s", due.rest)
	}
	r.quiet()
	r.appliedAt("the retry 2 s after the failure, though a later pass made the rest 2.8 s", first.at.Add(2*time.Second), other)
	r.quiet()
	r.unarmed("the timer once the retry paid the count")
	r.end()
	if lines := linesOf(t, r.logs, owedPassCappedMsg); len(lines) != 0 {
		t.Fatalf("the loop wrote %d lines %q for a wait of 2 s: %s", len(lines), owedPassCappedMsg, r.logs.String())
	}
}

// TestAnOwedPassDueWhenTheDaemonStopsIsNotApplied: a pass is owed and its rest has passed when the daemon's context
// ends, before the owed pass's loop starts. The loop returns without a try: no owed pass begins after the daemon stops.
func TestAnOwedPassDueWhenTheDaemonStopsIsNotApplied(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(owedPassStart)
	timer := newOwedPassTimer()
	timer.clock = clock
	tries := 0
	timer.apply = func(context.Context, string, intake.OwedPass) (intake.Result, error) {
		tries++
		return intake.Result{}, nil
	}
	timer.Passed(admit.PassReport{Fact: "intake.ControllerTick", Began: owedPassStart, Ended: owedPassStart})
	timer.Owe(1)
	clock.Set(owedPassStart.Add(time.Hour))
	w := &workflowRuntime{dispatchProject: "LEGION", bootID: "boot-a", log: jsonLogger(&syncBuffer{}), owedPasses: timer}
	ended, stop := context.WithCancel(context.Background())
	stop()
	w.wakeForOwedPasses(ended)
	if tries != 0 {
		t.Fatalf("the loop tried the owed pass %d times after the daemon's context ended; want none", tries)
	}
}

func TestAnOwedPassIsAppliedAfterTheRestOnTheWholeDaemon(t *testing.T) {
	t.Parallel()
	const root, boot = "LEGION-101", "owed-pass-test"
	r := &admissionStateRig{stateRig: newStateRig(t)}
	logged := &syncBuffer{}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, engine, 1, "LEGION", jsonLogger(logged))
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), engine, r.admission}
	w := &workflowRuntime{pool: r.pool, records: r.records, admission: r.admission,
		handlers: r.handlers, dispatchProject: "LEGION", bootID: boot, log: jsonLogger(logged),
		owedPasses: newOwedPassTimer()}
	r.admission.UseOwedPassTimer(w.owedPasses)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { w.wakeForOwedPasses(pg.Worker(running, pg.ClassSupervise)); close(stopped) }()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the owed-pass loop to end", stopped) })
	t.Cleanup(func() {
		if t.Failed() {
			owedCount, paid, last := r.admission.OwedPasses()
			t.Logf("admission owes %d passes, paid %d, last pass %+v; admission's and the timer's log:\n%s", owedCount, paid, last, logged.String())
		}
	})

	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutRankState(ctx, tx, "LEGION", record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now()}})
	})
	r.applyUnsettled(t, "controller", "tick", intake.ControllerTick{})
	r.waiting(t, root, "A")
	r.mirror(t, root, "todo")
	r.applyUnsettled(t, "dispatch", "rank", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: root, Rank: "0", HandedOver: true})

	testwait.Eventually(t, root+"'s slot, which the owed pass grants", func() bool {
		var slotted bool
		if err := r.pool.QueryRow(context.Background(), `select exists(select 1 from slots where issue = $1)`, root).Scan(&slotted); err != nil {
			t.Fatalf("read %s's slot: %v", root, err)
		}
		return slotted
	})
	passes := testwait.Until(t, "the owed pass's line", func() ([]map[string]any, bool) {
		lines := linesOf(t, logged, loadPassMsg)
		return lines, len(lines) >= 2
	})
	stop()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the owed pass's loop did not end with the daemon's stop")
	}
	if lines := linesOf(t, logged, loadPassMsg); len(lines) != 2 {
		t.Fatalf("admission wrote %d pass lines, want the tick's and the owed pass's: %v", len(lines), lines)
	}
	tick, owed := passes[0], passes[1]
	if tick["fact"] != "intake.ControllerTick" || tick["owed"] != false || tick["admitted"] != float64(0) {
		t.Fatalf("the first pass line is %v, want the tick's, owed false, admitting nothing", tick)
	}
	if owed["fact"] != "intake.OwedPass" || owed["owed"] != true || owed["paid"] != float64(1) || owed["admitted"] != float64(1) {
		t.Fatalf("the second pass line is %v, want the owed pass's, paying the event's owe and admitting %s", owed, root)
	}
	tickBegan, err := time.Parse(time.RFC3339Nano, fmt.Sprint(tick["began"]))
	if err != nil {
		t.Fatalf("the tick's line names no start: %v", err)
	}
	tickTook, ok := tick["duration"].(float64)
	if !ok {
		t.Fatalf("the tick's line names no duration: %v", tick)
	}
	owedBegan, err := time.Parse(time.RFC3339Nano, fmt.Sprint(owed["began"]))
	if err != nil {
		t.Fatalf("the owed pass's line names no start: %v", err)
	}
	tickEnded := tickBegan.Add(time.Duration(tickTook))
	want := max(owedPassRest, 2*time.Duration(tickTook))
	if rest := owedBegan.Sub(tickEnded); rest < want {
		t.Fatalf("the owed pass began %s after the tick's pass ended, want at least the rest %s, the larger of %s and twice the tick's pass of %s",
			rest, want, owedPassRest, time.Duration(tickTook))
	} else {
		t.Logf("the owed pass began %s after the tick's pass ended, the rest being %s", rest, want)
	}
	if owedCount, paid, _ := r.admission.OwedPasses(); owedCount != 1 || paid != 1 {
		t.Fatalf("admission owes %d passes and paid %d, want the event's one owed and paid", owedCount, paid)
	}
	var ids []string
	rows, err := r.pool.Query(context.Background(), `select event_id from processed_events where source = $1`, owedPassSource)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if prefix := "owed-pass:LEGION:" + boot + ":1:"; len(ids) != 1 || !strings.HasPrefix(ids[0], prefix) {
		t.Fatalf("processed_events holds the owed passes %v, want one under %s<the tick's end>", ids, prefix)
	}
}

func TestAdmissionRecoveryDoesNotPostponeAReopenedRootsOwedPass(t *testing.T) {
	t.Parallel()
	const root = "LEGION-205"
	r := &admissionStateRig{stateRig: newStateRig(t)}
	clock := clocktest.New(owedPassStart)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, engine, 1, "LEGION", quietLogger())
	r.admission.UseClock(clock.Now)
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), engine, r.admission}
	timer := newOwedPassTimer()
	timer.clock = clock
	r.admission.UseOwedPassTimer(timer)
	w := &workflowRuntime{pool: r.pool, records: r.records, admission: r.admission, handlers: r.handlers,
		dispatchProject: "LEGION", bootID: "reopen", log: quietLogger(), owedPasses: timer}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutRankState(ctx, tx, "LEGION", record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: clock.Now()}})
	})
	r.applyUnsettled(t, "controller", "tick-before-reopen", intake.ControllerTick{})
	r.waiting(t, root, "A")
	r.mirror(t, root, "todo")
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.OweMembers(ctx, tx, root)
	})
	hasSlot := func() bool {
		var slotted bool
		if err := r.pool.QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`, root).Scan(&slotted); err != nil {
			t.Fatal(err)
		}
		return slotted
	}
	for i := range 3 {
		clock.Advance(500 * time.Millisecond)
		if err := store.TransactAdmission(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.admission.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
			return err
		}); err != nil {
			t.Fatalf("recovery %d: %v", i+1, err)
		}
		if hasSlot() {
			t.Fatalf("recovery %d granted the slot while the root still needs its members", i+1)
		}
	}
	clock.Set(owedPassStart.Add(owedPassRest))
	due, owed := timer.due()
	if at := due.ended.Add(due.rest); !owed || at.After(clock.Now()) {
		t.Fatalf("three recoveries granted no slot, and the full pass is due at %s (owed=%t), want it due now at %s", at, owed, clock.Now())
	}
	if _, err := w.applyOwedAdmissionPass(t.Context(), due.eventID(w.dispatchProject, w.bootID), intake.OwedPass{Since: due.since}); err != nil {
		t.Fatal(err)
	}
	if !hasSlot() {
		t.Fatal("the full pass did not give the reopened root its slot")
	}
}

func TestAnOwedPassThatGivesALeftSlotIsNotDelayed(t *testing.T) {
	t.Parallel()
	const root = "LEGION-206"
	r := &admissionStateRig{stateRig: newStateRig(t)}
	clock := clocktest.New(owedPassStart)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, engine, 1, "LEGION", quietLogger())
	r.admission.UseClock(clock.Now)
	r.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Revision: 2, Open: true, Labeled: true, Status: "todo",
			Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	}, func(string) {})
	reads := 0
	r.admission.UseOrderRead(admit.OrderReadLimit, func(context.Context) error {
		reads++
		clock.Advance(admit.OrderReadLimit)
		return nil
	})
	timer := newOwedPassTimer()
	timer.clock = clock
	r.admission.UseOwedPassTimer(timer)
	w := &workflowRuntime{pool: r.pool, records: r.records, admission: r.admission,
		handlers:        []intake.Handler{blockers.NewMirror(r.records, "LEGION"), engine, r.admission},
		dispatchProject: "LEGION", bootID: "order", log: quietLogger(), owedPasses: timer}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutRankState(ctx, tx, "LEGION", record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: clock.Now()}})
	})
	r.waiting(t, root, "A")
	r.mirror(t, root, "todo")
	known := r.admission.ReadTaskAdmission(t.Context(), []string{root})
	for _, ctx := range []context.Context{known, t.Context(), t.Context(), t.Context()} {
		clock.Advance(owedPassRest / 4)
		if err := store.TransactAdmission(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	due, owed := timer.due()
	if at := due.ended.Add(due.rest); !owed || at.After(clock.Now()) {
		t.Fatalf("the first tick left the slot, the next three cannot give it, and the owed pass is due at %s (owed=%t), want it due now at %s",
			at, owed, clock.Now())
	}
	if _, err := w.applyOwedAdmissionPass(known, due.eventID(w.dispatchProject, w.bootID), intake.OwedPass{Since: due.since}); err != nil {
		t.Fatal(err)
	}
	if got := slotHolders(t, r.pool); reads != 1 || !slices.Equal(got, []string{root}) {
		t.Fatalf("after %d reads of the order the slots are at %v, want one read and %s", reads, got, root)
	}
	if got := timer.rest(); got != owedPassRest {
		t.Errorf("a pass that waited %s for the order makes the next one rest %s, want %s", admit.OrderReadLimit, got, owedPassRest)
	}
}

func TestATaskConfirmationOwesItsPass(t *testing.T) {
	t.Parallel()
	const root, token = "LEGION-208", "legion-legion-legion-208-architect"
	r := &admissionStateRig{stateRig: newStateRig(t)}
	logged := &syncBuffer{}
	clock := clocktest.New(owedPassStart)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, engine, 1, "LEGION", jsonLogger(logged))
	r.admission.UseClock(clock.Now)
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), engine, r.admission}
	timer := newOwedPassTimer()
	timer.clock = clock
	w := &workflowRuntime{pool: r.pool, records: r.records, admission: r.admission,
		handlers: r.handlers, dispatchProject: "LEGION", bootID: "confirm-test", log: jsonLogger(logged), owedPasses: timer}
	r.admission.UseOwedPassTimer(timer)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { w.wakeForOwedPasses(pg.Worker(running, pg.ClassSupervise)); close(stopped) }()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the owed-pass loop to end", stopped) })

	r.running(t, root, "A")
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutRootAsk(ctx, tx, record.RootAsk{Issue: root, Ask: "ask-q", Kind: record.AskQuestion,
			Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5, ByTree: true}); err != nil {
			return err
		}
		if err := records.Declare(ctx, tx, root, record.EventMark{Seq: 5}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'LEGION', $2, $2, 'architect', 1, 'ses_architect', '', 'working', 0, 0, 0, 0)`, token, root); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ($1, 'outbox:7', 'Decompose it.', now(), 1, 'admitted')`, token)
		return err
	})
	r.applyUnsettled(t, "controller", "tick", intake.ControllerTick{})
	if got := readIssue(t, r.pool, root); got.Phase != phase.Admitted {
		t.Fatalf("root phase before confirmation = %s, want admitted", got.Phase)
	}
	if _, err := r.pool.Exec(t.Context(), `update pending_task_deliveries set confirmed_at = now() where claim_token = $1`, token); err != nil {
		t.Fatal(err)
	}
	owedNow := func() uint64 {
		timer.mu.Lock()
		defer timer.mu.Unlock()
		return timer.owed
	}
	owedBefore := owedNow()
	confirmedAt := clock.Now()
	r.applyUnsettled(t, "supervise", "confirmation", intake.TaskConfirmed{Issue: root, Role: claim.RoleArchitect, Generation: 1})
	for _, line := range linesOf(t, logged, loadPassMsg) {
		if line["fact"] == "intake.TaskConfirmed" {
			t.Fatalf("the confirmation ran a pass of its own: %v", line)
		}
	}
	if got := readIssue(t, r.pool, root); got.Phase != phase.Admitted {
		t.Fatalf("root phase at confirmation = %s, want admitted until the owed pass", got.Phase)
	}
	if got := owedNow(); got != owedBefore+1 {
		t.Fatalf("owed count after the confirmation = %d, want %d", got, owedBefore+1)
	}
	due, owed := timer.due()
	if !owed {
		t.Fatal("the confirmation left no pass owed")
	}
	deadline := confirmedAt.Add(due.rest)
	testwait.Until(t, "the owed-pass timer to arm", func() ([]time.Time, bool) {
		armed := clock.Armed()
		return armed, len(armed) == 1
	})
	clock.Set(deadline)
	var owedPass map[string]any
	testwait.WithinPolling(t, 10*time.Second, 25*time.Millisecond, "the owed pass by the rest the timer computed", func() bool {
		lines := linesOf(t, logged, loadPassMsg)
		if len(lines) < 2 {
			return false
		}
		owedPass = lines[1]
		return true
	})
	if owedPass["fact"] != "intake.OwedPass" || owedPass["owed"] != true {
		t.Fatalf("second pass = %v, want the timer's owed pass", owedPass)
	}
	beganText, _ := owedPass["began"].(string)
	began, err := time.Parse(time.RFC3339Nano, beganText)
	nanos, isNumber := owedPass["duration"].(float64)
	if err != nil || !isNumber {
		t.Fatalf("owed pass line %v: began %q (%v), duration %v, want a time and integer nanoseconds", owedPass, beganText, err, owedPass["duration"])
	}
	took := time.Duration(nanos)
	if committed, bound := began.Add(took), confirmedAt.Add(due.rest+took); committed.After(bound) {
		t.Fatalf("the owed pass committed at %s, after the rest %s and its duration %s from the confirmation at %s", committed, due.rest, took, confirmedAt)
	}
	testwait.WithinPolling(t, 10*time.Second, 25*time.Millisecond, "the root to wait on the person once the owed pass committed", func() bool {
		return readIssue(t, r.pool, root).Phase == phase.AwaitingPerson
	})
}

const loadPassMsg = "admission: pass"

const loadOwedFailedMsg = "admission: the owed pass failed; the pass stays owed"

const (
	owedPassCappedMsg    = "admission: the owed pass keeps failing; it tries again at its longest wait until a try applies"
	owedPassRecoveredMsg = "admission: the owed admission work applied after the owed pass failed"
)
