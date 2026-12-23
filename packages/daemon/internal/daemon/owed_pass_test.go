package daemon

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// owedPassStart is the fake clock's first reading in each row of the owed pass's timer.
var owedPassStart = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// owedPassApply is one apply of the owed pass's timer: the fake clock's reading at it, its event id
// and its fact.
type owedPassApply struct {
	at      time.Time
	eventID string
	fact    intake.OwedPass
}

// owedPassRig is the daemon's timer for the owed admission pass (owedPassTimer) on a fake clock,
// with its loop running (wakeForOwedPasses) and a counting fact applier in place of
// intake.ApplyFact. Each apply is counted, handed to the test once answered, and answered by
// answer, which by default is ran: the owed pass runs, and its commit reports it before the apply
// returns, as admission's commit hook does before ApplyFact returns. The test plays admission: it
// tells the timer each owe and each other pass (owe, passed), as admission's commit hooks do. The
// loop logs as JSON into logs.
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

// end stops the loop and waits for it to return.
func (r *owedPassRig) end() {
	r.ended.Do(func() {
		r.stop()
		testwait.Receive(r.t, "the owed pass's loop to return once its context ended", r.stopped)
	})
}

// answerWith answers the nth apply, counted from 1, with answer in place of ran.
func (r *owedPassRig) answerWith(answer func(n int, apply owedPassApply) (intake.Result, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

// apply is the loop's fact applier.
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

// ran is the owed pass apply runs, taking no time on the fake clock: its commit reports it, paying
// the count its event id names, which is the owed count admission read as the pass began.
func (r *owedPassRig) ran(apply owedPassApply) (intake.Result, error) {
	r.timer.Passed(admit.PassReport{Fact: "intake.OwedPass", Owed: true, Began: apply.at, Ended: r.clock.Now(), Paid: r.countOf(apply.eventID)})
	return intake.Result{}, nil
}

// countOf is the owed count eventID names (owed-pass:<project>:<boot>:<count>:<end>).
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

// owe is the commit hook of a fact that owed a pass, or a catch-up release, with the owed count
// after it.
func (r *owedPassRig) owe(owed uint64) { r.timer.Owe(owed) }

// passed is the commit hook of a pass of fact that took took and ends now, paying paid.
func (r *owedPassRig) passed(fact string, took time.Duration, paid uint64) admit.PassReport {
	now := r.clock.Now()
	report := admit.PassReport{Fact: fact, Began: now.Add(-took), Ended: now, Paid: paid}
	r.timer.Passed(report)
	return report
}

// next is the loop's next apply, once answered.
func (r *owedPassRig) next(what string) owedPassApply {
	r.t.Helper()
	return testwait.Receive(r.t, what, r.applied)
}

// count is how many applies the loop made.
func (r *owedPassRig) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.applies)
}

// armedAt waits until the loop's one timer is armed for at, and nothing else is.
func (r *owedPassRig) armedAt(what string, at time.Time) {
	r.t.Helper()
	testwait.Until(r.t, what+fmt.Sprintf(" (the timer armed for %s alone)", at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(at)
	})
}

// unarmed waits until the loop's timer is armed for nothing.
func (r *owedPassRig) unarmed(what string) {
	r.t.Helper()
	testwait.Until(r.t, what+" (no timer armed)", func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 0
	})
}

// quiet wakes the loop twice and waits until it has taken each wake, so it has finished the step
// it was in when quiet began and waits again: a check after it reads what that step armed or
// applied, rather than racing it.
func (r *owedPassRig) quiet() {
	r.t.Helper()
	for range 2 {
		r.timer.wake()
		testwait.Eventually(r.t, "the owed pass's loop to take its wake", func() bool { return len(r.timer.moved) == 0 })
	}
}

// appliedAt waits for the loop to arm its timer for at alone, then moves the clock to at and
// answers the apply made there, which names since, the start of the pass the rest ran from.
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

// wantEventID holds that apply's event id is the one the boot gives the owed count paid after a pass
// that ended at end.
func wantEventID(t *testing.T, apply owedPassApply, boot string, count uint64, end time.Time) {
	t.Helper()
	if want := fmt.Sprintf("owed-pass:LEGION:%s:%d:%d", boot, count, end.UnixNano()); apply.eventID != want {
		t.Fatalf("the owed pass's event id is %q, want %q", apply.eventID, want)
	}
}

// The daemon's one timer for the owed admission pass (wakeForOwedPasses), one subtest per row of
// its state table: a fact the pass rule owes a pass for runs none (admit's Admission.Apply), and the
// timer applies intake.OwedPass once the owed count stands above the count paid and the rest since
// the last pass of any kind ended has passed, the larger of owedPassRest and twice the summed
// duration of the passes of its cycle (owedPassTimer.Passed). Admission's side of each row is
// played by the test, through the reports admission's commit hooks send (admit.OwedPassTimer), on
// internal/clock's fake, with a counting fact applier in place of intake.ApplyFact.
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

	t.Run("5: a failed apply stays owed, warns with its count of failures in a row, and applies again after the rest", func(t *testing.T) {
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
		second := r.appliedAt("the apply after the rest from the first failure", first.at.Add(owedPassRest), last)
		third := r.appliedAt("the apply after the rest from the second failure", second.at.Add(owedPassRest), last)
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
		lines := linesOf(t, r.logs, loadOwedFailedMsg)
		if len(lines) != 2 {
			t.Fatalf("the loop wrote %d lines %q, want one for each failure: %s", len(lines), loadOwedFailedMsg, r.logs.String())
		}
		for i, line := range lines {
			if line["level"] != "WARN" || line["failures"] != float64(i+1) || line["error"] != fmt.Sprintf("the database refused apply %d", i+1) {
				t.Fatalf("failure %d's line is %v, want a warning naming its error and %d failures in a row", i+1, line, i+1)
			}
		}
	})

	t.Run("6: an apply answered as a duplicate is paid once its late hook reports, and applied no second time", func(t *testing.T) {
		t.Parallel()
		r := newOwedPassRig(t, "boot-a")
		r.passed(tick, 0, 0)
		r.clock.Advance(time.Hour)
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n == 1 {
				// The fact committed once already, and that commit's outcome was unknown: its
				// hooks, the pass's report among them, run late.
				return intake.Result{Duplicate: true}, nil
			}
			return r.ran(apply)
		})
		r.owe(1)
		duplicate := r.next("the apply answered as a duplicate")
		// The commit's outcome is settled some seconds later, past the rest, and the pass's hooks
		// run then: the loop applies nothing under the same event id meanwhile.
		r.clock.Advance(5 * time.Second)
		if n := r.count(); n != 1 {
			t.Fatalf("the loop applied %d times before the duplicate's pass reported, want the one apply", n)
		}
		late := admit.PassReport{Fact: "intake.OwedPass", Owed: true, Began: duplicate.at, Ended: r.clock.Now(), Paid: 1}
		r.timer.Passed(late)
		// A later owe applies under the next count, after the rest from the late report, twice as
		// long as the pass it reports, which ran to its late hook and is the one pass of its cycle:
		// the count the duplicate stood for is paid.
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
		// The commit hook of a fact that committed before that pass ended runs after its report.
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
		// The pause stops the pass where it begins, and the pass pays the count it read all the
		// same (admit's promoteHolds): its report is any pass's.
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
		// A controller tick takes the fact lock at T+0.4 s, reads the owed count 1 and commits at
		// T+0.5 s.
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
		// Admission's release of a boot catch-up hold, made outside any fact, raises the owed
		// count and tells the timer (admit's ReleaseCatchUp); it reads and writes no record.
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
			// Between the timer's firing and the owed fact's turn, a rank read's pass took the
			// fact lock, paid the count 1 it read and committed, and a fact owed one more pass
			// after that pass began. Under the lock the owed fact finds a pass begun after its
			// Since, so it runs no pass and pays nothing (admit's applyOwedPass): nothing reports.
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
		// A rank read's pass begins 1 s after the owed pass ended, within its rest, reads the owed
		// count 2 and takes 2.5 s.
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
		// A controller tick begins 1.2 s after the first pass ended, within the floor though past
		// twice that pass, reads the owed count 1 and takes 0.6 s.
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
		// The owed pass of 1.5 s opens a cycle of its own: the next rest is twice it, 3 s, neither
		// twice the 4.5 s of both passes nor the 2 s floor.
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
		// A rank read's pass begins now, and its commit's outcome is unknown: its hooks, its report
		// among them, wait for the store's answer.
		began := r.clock.Now()
		r.answerWith(func(n int, apply owedPassApply) (intake.Result, error) {
			if n > 1 {
				return r.ran(apply)
			}
			// Under the fact lock the owed fact finds the rank read's pass unsettled and begun
			// after its Since, so it runs no pass, and its commit reports that pass with the owed
			// fact's start as its end, paying nothing (admit's bounded): a pass of 1.5 s.
			r.timer.Passed(admit.PassReport{Fact: "intake.RankDecisionRead", Began: began, Ended: apply.at})
			return intake.Result{}, nil
		})
		r.clock.Advance(1500 * time.Millisecond)
		r.owe(1)
		r.next("the owed fact that bounds the rank read's pass")
		r.armedAt("the owed pass 3 s after the bound, twice the bounded pass", began.Add(4500*time.Millisecond))
		// A controller tick begins 0.5 s after the bound, within the rest, reads the owed count 1
		// and takes 0.5 s.
		r.clock.Advance(time.Second)
		listed := r.passed(tick, 500*time.Millisecond, 1)
		r.unarmed("the timer once the tick paid the count")
		// The rank read's own hook runs once the store answers, after the tick's report: it reports
		// the same pass, begun before the tick, ending at the hook and paying the count 0 it read.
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
				// The pass works for 3 s, and then its fact fails: its transaction rolls back, so
				// nothing reports the pass.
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
		// The failed pass paid nothing and is not the pass the rest runs from: the apply after it
		// names the tick's start as its Since, under the event id of the tick's end.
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
				// The pass works for 3 s, and the store cannot say whether its fact committed: its
				// own late hook or the next owed pass's bound of its end reports it through Passed
				// once it settles (admit's passed, bounded).
				r.clock.Advance(3 * time.Second)
				return intake.Result{}, fmt.Errorf("apply %d: %w", n, pg.ErrCommitOutcomeUnknown)
			}
			return r.ran(apply)
		})
		r.owe(1)
		failed := r.next("the apply that takes 3 s and fails with its commit's outcome unknown")
		// The cycle held the tick's 0 s before the failure, so the rest stays the 2 s floor.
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

// The owed pass on the daemon's own handlers, its timer running at the production rest: a Dispatch
// event of a recorded root owes the pass its records ask for and runs none, and the timer's pass,
// intake.OwedPass applied through intake.ApplyFact once the rest has passed since the last pass
// ended, the larger of owedPassRest and twice the tick's pass, the one pass of its cycle, admits the
// root to the free slot. Each pass's `admission: pass` line names its fact: the controller tick's
// before the event, and the owed pass's after it, which paid the event's owe and admitted the root,
// so the event ran no pass of its own. The owed pass is the one `owed-pass` row of
// processed_events.
//
// The rest is real time, which the test waits out, in the form of
// TestTheAdmissionBlockALingerDeadlineChangesIsPublishedAtTheDeadline; it bounds the owed pass
// from below only.
func TestAnOwedPassIsAppliedAfterTheRestOnTheWholeDaemon(t *testing.T) {
	t.Parallel()
	const root, boot = "LEGION-101", "owed-pass-test"
	r := &admissionStateRig{stateRig: newStateRig(t)}
	logged := &syncBuffer{}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, engine, 1, "LEGION", jsonLogger(logged))
	r.handlers = []intake.Handler{blockers.NewMirror(r.records, "LEGION"), engine, r.admission}
	w := &workflowRuntime{pool: r.pool, handlers: r.handlers, dispatchProject: "LEGION", bootID: boot, log: jsonLogger(logged),
		owedPasses: newOwedPassTimer()}
	r.admission.UseOwedPassTimer(w.owedPasses)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { w.wakeForOwedPasses(pg.Worker(running, pg.ClassSupervise)); close(stopped) }()
	t.Cleanup(func() { stop(); testwait.Receive(t, "the owed-pass loop to end", stopped) })
	// Registered after the stop, so it runs before it.
	t.Cleanup(func() {
		if t.Failed() {
			owedCount, paid, last := r.admission.OwedPasses()
			t.Logf("admission owes %d passes, paid %d, last pass %+v; admission's and the timer's log:\n%s", owedCount, paid, last, logged.String())
		}
	})

	// The last pass before the event: a controller tick's, over a project with nothing in it.
	r.applyUnsettled(t, "controller", "tick", intake.ControllerTick{})
	// A root waiting for the one slot, recorded with no pass after it.
	r.waiting(t, root, "A")
	r.mirror(t, root, "todo")
	// A new run starts only on a current delivery-rank decision that covers the line it starts in.
	// No rank reader runs here, so the test stores the decision that starts the root, which waits
	// for the slot alone, as one that has read the root's event at Seq 2 below: the event then
	// changes nothing that decision read, and the owed pass starts the root on it.
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{root}, []string{root})
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		state, err := r.records.RankState(ctx, tx, "LEGION")
		if err != nil || state.Decision == nil {
			return fmt.Errorf("read the seeded rank state = %+v: %w", state, err)
		}
		if _, read := state.Decision.ReadSet.Issues[root]; !read {
			return fmt.Errorf("the seeded decision read no issue %s: %+v", root, state.Decision.ReadSet)
		}
		state.Decision.ReadSet.Issues[root] = 2
		return r.records.PutRankState(ctx, tx, "LEGION", state)
	}); err != nil {
		t.Fatalf("seed the decision that has read %s's event: %v", root, err)
	}
	// Its Dispatch event, newer than its record, which the mirror and admission write: the fact
	// owes its pass.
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

// Confirming an architect's task owes a pass even though the supervisor stored the confirmation
// outside the fact transaction. The confirmation runs no pass of its own; the owed-pass timer runs
// it, and the root waits on the person once that pass commits: within the rest the timer computes
// and the duration the owed pass logs.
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
	w := &workflowRuntime{pool: r.pool, handlers: r.handlers, dispatchProject: "LEGION", bootID: "confirm-test", log: jsonLogger(logged), owedPasses: timer}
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
	// The fake clock stands at the rest the timer computed: a pass armed later never fires, so a
	// bounded real wait tells an owed pass at the rest from one delayed past it.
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
	// The root moves when the owed pass commits, so its deadline is the rest plus that pass's own
	// duration.
	took := time.Duration(nanos)
	if committed, bound := began.Add(took), confirmedAt.Add(due.rest+took); committed.After(bound) {
		t.Fatalf("the owed pass committed at %s, after the rest %s and its duration %s from the confirmation at %s", committed, due.rest, took, confirmedAt)
	}
	testwait.WithinPolling(t, 10*time.Second, 25*time.Millisecond, "the root to wait on the person once the owed pass committed", func() bool {
		return readIssue(t, r.pool, root).Phase == phase.AwaitingPerson
	})
}

const // loadPassMsg is admission's line for each pass it ran, once the pass's transaction committed
// (admit's logPass).
loadPassMsg = "admission: pass"

const // loadOwedFailedMsg is the owed-pass timer's line for an apply of the owed pass that failed
// (wakeForOwedPasses).
loadOwedFailedMsg = "admission: the owed pass failed; the pass stays owed"
