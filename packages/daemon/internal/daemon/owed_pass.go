package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	clocks "github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// owedPassRest is the floor of the rest the owed admission pass keeps after the last pass of any
// kind ended: the next owed pass begins no sooner than the larger of it and twice the summed
// duration of the passes of the rest's cycle after that end (owedPassTimer.Passed), so the owed
// passes hold the fact lock at most a third of the time, whatever the project's size, and the
// timer waits longer after the synchronous passes that fell in its rest. A test lowers it
// (workflowRuntime.owedRest).
const owedPassRest = 2 * time.Second

// owedPassSource is the source of the owed pass's facts in processed_events.
const owedPassSource = "owed-pass"

// owedPassClock is what the owed pass's timer reads and waits on: the methods of the clock
// package's Clock it takes (imported as clocks, since this package's clock spells GitHub's time).
type owedPassClock interface {
	Now() time.Time
	NewTimer(d time.Duration) clocks.Timer
}

// owedPassTimer carries what admission owes and pays of the owed pass (admit's pass rule,
// Admission.Apply) to the loop that holds the daemon's one timer for it (wakeForOwedPasses):
// admission tells it each owe with the owed count after it, and each committed pass with the count
// that pass paid (admit.OwedPassTimer, which openWorkflow registers it as). Both come from commit
// hooks that hold the fact turn (intake.OnCommitBeforeNextFact), from a catch-up hold's release
// on whichever goroutine makes it (admit.Admission.ReleaseCatchUp), or from a tree cleanup's
// confirmation on the outbox lane or an API handler (admit.Admission.TreeCleanupConfirmed), so
// each records under the mutex and wakes the loop with a send that never waits. The hooks of a
// commit whose outcome was unknown run late, after the reports of later commits, so the owed count
// kept is the largest told, the count paid the largest paid, and the last pass the one that began
// last, as admission keeps its own.
type owedPassTimer struct {
	// clock is what the rest is read and waited on: clocks.Real in the daemon, a test's fake.
	clock owedPassClock
	// apply applies the owed pass's fact under its event id: nil, in the daemon, is
	// intake.ApplyFact through the runtime's handlers; a test counts the applies through it.
	apply func(ctx context.Context, eventID string, fact intake.OwedPass) (intake.Result, error)

	mu         sync.Mutex
	owed, paid uint64
	// floor is the rest's floor: owedPassRest until the loop starts (wakeForOwedPasses), which sets
	// the lower floor a test gives it (workflowRuntime.owedRest).
	floor time.Duration
	// last is the committed pass that began last among those reported, and ended is when its
	// report reached the timer, zero before the first. The rest after that pass starts at ended,
	// on the timer's clock. Failed applies extend workEnded instead. A report's own times are on
	// the daemon's clock, which a test may hold still or move on, so only its duration is read
	// from them, and its start names the pass (cycle).
	last  admit.PassReport
	ended time.Time
	// cycle is the starts of the passes of the rest's cycle, each counted once (count): the first
	// pass that began once the last rest had run out, then every pass that began after it, before
	// the next rest ran out, the committed passes reported (Passed) and the timed passes whose apply
	// failed (failedApply) alike. sum is their summed duration (rest).
	cycle []time.Time
	sum   time.Duration
	// workEnded is the latest end of work counted in the cycle, including failed applies.
	workEnded time.Time
	// moved wakes the loop to read the counts again, one wake waiting at most.
	moved chan struct{}
}

func newOwedPassTimer() *owedPassTimer {
	return &owedPassTimer{clock: clocks.Real(), floor: owedPassRest, moved: make(chan struct{}, 1)}
}

// Owe is the owe of a fact, a catch-up release or a tree cleanup's confirmation, with the owed
// count after it.
func (o *owedPassTimer) Owe(owed uint64) {
	o.mu.Lock()
	o.owed = max(o.owed, owed)
	o.mu.Unlock()
	o.wake()
}

// Passed is a committed pass's report: it paid the owed count it read when it began, and the rest
// runs from its end where it began after every pass reported before it. It counts the pass in the
// rest's cycle by its start on the timer's clock, its report's arrival less its duration (count).
func (o *owedPassTimer) Passed(report admit.PassReport) {
	now := o.clock.Now()
	took := report.Ended.Sub(report.Began)
	o.mu.Lock()
	o.paid = max(o.paid, report.Paid)
	o.count(report.Began, now.Add(-took), took)
	if !report.Began.Before(o.last.Began) {
		o.last, o.ended = report, now
	}
	o.mu.Unlock()
	o.wake()
}

// failedApply counts the timed pass whose apply began at began and failed at failed, both on the
// timer's clock, in the rest's cycle as Passed counts a committed pass (count), so the rest after
// the failure is twice the cycle's work, that pass's among it, where that is above the floor
// (wakeForOwedPasses). It pays nothing, and it is neither the last pass nor its end: the next
// owed pass names the last committed pass's start as its Since, which admission's stale check
// reads (admit's applyOwedPass).
func (o *owedPassTimer) failedApply(began, failed time.Time) {
	o.mu.Lock()
	o.count(began, began, failed.Sub(began))
	o.mu.Unlock()
}

// count counts one pass once in the rest's cycle: began names it (its report's start, or a failed
// apply's start), start is when it began on the timer's clock, and took is its duration. A pass
// whose start is at or beyond workEnded plus the cycle's rest opens a new cycle with its own
// duration alone, and one that began before adds its duration to the cycle's. A pass the cycle
// counted already adds nothing: the late hook of a commit whose outcome was unknown reports its
// pass again after an owed pass bounded that pass's end (admit's bounded). Nor does a pass that
// began before the cycle's first, which the cycle does not hold. The caller holds the mutex.
func (o *owedPassTimer) count(began, start time.Time, took time.Duration) {
	switch {
	case len(o.cycle) > 0 && (began.Before(o.cycle[0]) || slices.Contains(o.cycle, began)):
		return
	case !start.Before(o.workEnded.Add(o.rest())):
		o.cycle, o.sum = append(o.cycle[:0], began), took
	default:
		o.cycle, o.sum = append(o.cycle, began), o.sum+took
	}
	if end := start.Add(took); end.After(o.workEnded) {
		o.workEnded = end
	}
}

// rest is the rest after the last pass: twice the summed duration of the cycle's passes, and never
// less than the floor. The caller holds the mutex.
func (o *owedPassTimer) rest() time.Duration {
	return max(o.floor, 2*o.sum)
}

func (o *owedPassTimer) wake() {
	select {
	case o.moved <- struct{}{}:
	default:
	}
}

// owedPassDue is the owed pass the loop applies next: the owed count it pays, the start of the pass
// the rest runs from (intake.OwedPass's Since), when that pass ended as the timer heard it (zero
// where it heard of none), and the rest, the larger of the floor and twice the summed duration of
// the passes of that pass's cycle.
type owedPassDue struct {
	count uint64
	since time.Time
	ended time.Time
	rest  time.Duration
}

// due is the owed pass the counts stand for, with the rest the cycle's passes call for, and false
// where none is owed: the owed count is not above the count paid.
func (o *owedPassTimer) due() (owedPassDue, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.owed <= o.paid {
		return owedPassDue{}, false
	}
	return owedPassDue{count: o.owed, since: o.last.Began, ended: o.ended, rest: o.rest()}, true
}

// eventID is the owed pass's event id: the project, the boot, the owed count it pays and the end of
// the pass the rest ran from, in Unix nanoseconds (0 for none). processed_events is keyed on source
// and id alone and keeps every fact, so another boot's pass of the same count is a fact of its own;
// an apply tried again after a commit whose outcome was unknown is the same fact, which ApplyFact
// answers as a duplicate; and the apply after a pass that took the fact lock first (admit's
// applyOwedPass) measures its rest from that pass's end, so it is a fact of its own too.
func (d owedPassDue) eventID(project, boot string) string {
	var end int64
	if !d.ended.IsZero() {
		end = d.ended.UnixNano()
	}
	return fmt.Sprintf("owed-pass:%s:%s:%d:%d", project, boot, d.count, end)
}

// wakeForOwedPasses holds the daemon's one timer for the owed admission pass, until ctx ends. A fact
// the pass rule owes a pass for runs none (admit's Admission.Apply), and this applies the pass it
// owes, intake.OwedPass, once the owed count stands above the count paid and the rest since the last
// pass of any kind ended has passed: the larger of owedPassRest (owedRest, which a test lowers) and
// twice the summed duration of the passes of its cycle, the first pass that began once the last rest
// had run out and every pass of any kind that began after it (owedPassTimer.Passed). An owe after a
// longer quiet applies at once, and the passes before the quiet count for nothing. The fact names
// the start of the pass the rest ran from (Since), and admission reads the rest again under the fact
// lock: where another pass, a rank read's or a tick's, took the lock between the timer's firing and
// the fact, the fact runs no pass and pays nothing, and the timer waits its rest from that pass's
// end. Every pass that commits pays the owed count it read and reports itself before the next fact
// can take its turn, so the counts the loop reads after an apply hold every pass before it.
//
// An apply that fails leaves the pass owed: the loop writes one warning with the error and the count
// of failures in a row, counts the failed pass in the rest's cycle by the time from just before its
// apply to the apply's return, as a committed pass counts (owedPassTimer.failedApply), and applies
// again once the rest from the failure has passed, twice the cycle's work, the failed pass's among
// it, and never less than the floor. The failed pass pays nothing and moves neither the pass the
// rest runs from nor that pass's end. An apply whose commit's outcome the store could not say
// (pg.ErrCommitOutcomeUnknown) is not counted there: that pass reports itself through Passed
// once it settles, by its own late hook or by the next owed pass's bound of its end (admit's
// bounded), so counting it at the failure too would count it twice. An apply that is answered, a
// duplicate included, is not made again under the same event id: a duplicate is a fact whose
// commit's outcome was unknown, whose pass pays the count once its hooks run late, and a fact that
// ran no pass moved nothing its event id is keyed on, so the loop waits for an owe or a report
// that does.
func (w *workflowRuntime) wakeForOwedPasses(ctx context.Context) {
	o := w.owedPasses
	// A runtime openWorkflow did not build, a test's, registered no timer: no pass reports to it.
	if o == nil {
		return
	}
	if w.owedRest > 0 {
		o.mu.Lock()
		o.floor = w.owedRest
		o.mu.Unlock()
	}
	apply := o.apply
	if apply == nil {
		apply = func(ctx context.Context, eventID string, fact intake.OwedPass) (intake.Result, error) {
			return intake.ApplyFact(ctx, w.pool, owedPassSource, eventID, fact, w.handlers...)
		}
	}
	timer := o.clock.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var (
		armed, failed time.Time
		answered      string
		failures      int
	)
	for {
		var at time.Time
		if due, owed := o.due(); owed {
			eventID := due.eventID(w.dispatchProject, w.bootID)
			if eventID != answered {
				at = due.ended.Add(due.rest)
				if retry := failed.Add(due.rest); failures > 0 && retry.After(at) {
					at = retry
				}
				if !at.After(o.clock.Now()) {
					timer.Stop()
					armed = time.Time{}
					began := o.clock.Now()
					if _, err := apply(ctx, eventID, intake.OwedPass{Since: due.since}); err != nil {
						if ctx.Err() != nil {
							return
						}
						failures++
						failed = o.clock.Now()
						// A pass whose commit's outcome is unknown reports itself through Passed
						// once it settles (admit's passed or bounded): counted here too, it would
						// count twice.
						if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
							o.failedApply(began, failed)
						}
						w.log.Warn("admission: the owed pass failed; the pass stays owed", "error", err, "failures", failures)
					} else {
						answered, failures = eventID, 0
					}
					continue
				}
			}
		}
		if !at.Equal(armed) {
			armed = at
			timer.Stop()
			if !armed.IsZero() {
				timer.Reset(armed.Sub(o.clock.Now()))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-o.moved:
		case <-timer.C():
			armed = time.Time{}
		}
	}
}
