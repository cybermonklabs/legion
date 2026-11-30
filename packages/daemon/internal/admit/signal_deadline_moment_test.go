package admit

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// S5: where a signal crosses its limit with no event, the firing of the project's one deadline
// runs an admission pass. An event's pass whose gate reads the signals a second before the
// deadline T, where the kill committed at 11:25 leaves its hour, holds the root the kills hold at
// their limit, and the pass ends a second after T. It judged nothing of the crossing at T, so T
// must stay committed, at its moment and under its fence, and its firing must run the pass that
// starts the root. Judged at the pass's end, the deadline would be replaced by the next crossing,
// none, under a fence one higher, and T's firing would be stale. The admission's clock answers
// T-1s at its first reading in the pass, the gate's, and T+1s after it.
func TestSignalDeadlineAPassJudgesAtTheMomentItsGateRead(t *testing.T) {
	pool := migratedPool(t)
	lt := newLiveTest(t, 2, nil, on(map[string]float64{signals.Kills: 1}))
	lt.boot(t, pool, fixedNow.Add(-7*time.Hour), "acme-owner@example.invalid")
	acmeQueuedRoot(t, pool, gateQueued, "b")
	lt.kill(t, pool, 1, clockAt(11, 25, 0))
	waiting, started := "the trees open of [ACME-301] are []", "the trees open of [ACME-301] are [ACME-301]"
	if got := openedWord(t, pool, gateQueued); got != waiting {
		t.Fatalf("after the kill's pass: %s, want the root held by the kills at their limit", got)
	}
	committed := committedDeadline(t, pool)
	if !committed.Set || !committed.Due.Equal(clockAt(12, 25, 0)) {
		t.Fatalf("the committed deadline is %+v, want 12:25:00, where the kill leaves its hour", committed)
	}
	var readings atomic.Int32
	lt.admission.now = func() time.Time {
		if readings.Add(1) == 1 {
			return committed.Due.Add(-time.Second)
		}
		return committed.Due.Add(time.Second)
	}
	lt.resume(t, pool, "resume-across-the-deadline")
	if got := openedWord(t, pool, gateQueued); got != waiting {
		t.Fatalf("after the resume's pass, whose gate read the signals at 12:24:59: %s, want the root still held by the kills at their limit", got)
	}
	if got := committedDeadline(t, pool); got != committed {
		t.Errorf("after the resume's pass, whose gate read the signals at 12:24:59 and which ended at 12:25:01, the committed deadline is %+v, want %+v as it stood",
			got, committed)
	}
	lt.at(committed.Due)
	passes := lt.passCount()
	applyThrough(t, pool, lt.admission, "signals", "fire-after-the-pass", intake.SignalDeadline{At: committed.Due, Fence: committed.Fence})
	if got := lt.passesFrom(passes); !slices.Equal(got, []signals.PassKind{signals.PassDeadline}) {
		t.Errorf("the firing of the deadline committed at 12:25:00 (fence %d) ran the passes %v, want its deadline's", committed.Fence, got)
	}
	if got := openedWord(t, pool, gateQueued); got != started {
		t.Errorf("after the firing: %s, want the root started by the deadline's pass", got)
	}
}

// S5: the firing's own pass judges no earlier than the deadline's moment. The firing of the
// deadline T, where the kill committed at 11:25 leaves its hour, is found due at T
// (deadlineRuns), and the wall clock then steps back a second across T before the pass's gate
// reads the signals. Judged at the clock, the gate would find the kills at their limit and hold
// the root, and the pass would compute T again, which arms nothing, so the root would wait for the
// next event. Judged at T, the pass starts the root. The admission's clock answers T up to and at
// the firing's check, and T-1s after it.
func TestSignalDeadlineAFiringsPassJudgesAtItsMomentThoughTheClockStepsBack(t *testing.T) {
	pool := migratedPool(t)
	lt := newLiveTest(t, 2, nil, on(map[string]float64{signals.Kills: 1}))
	lt.boot(t, pool, fixedNow.Add(-7*time.Hour), "acme-owner@example.invalid")
	acmeQueuedRoot(t, pool, gateQueued, "b")
	lt.kill(t, pool, 1, clockAt(11, 25, 0))
	if got := openedWord(t, pool, gateQueued); got != "the trees open of [ACME-301] are []" {
		t.Fatalf("after the kill's pass: %s, want the root held by the kills at their limit", got)
	}
	committed := committedDeadline(t, pool)
	if !committed.Set || !committed.Due.Equal(clockAt(12, 25, 0)) {
		t.Fatalf("the committed deadline is %+v, want 12:25:00, where the kill leaves its hour", committed)
	}
	var stepped atomic.Bool
	lt.admission.now = func() time.Time {
		if stepped.Load() {
			return committed.Due.Add(-time.Second)
		}
		stepped.Store(calledFrom("deadlineRuns"))
		return committed.Due
	}
	var gateAt []time.Time
	read := lt.admission.signalRead
	lt.admission.signalRead = func(ctx context.Context, tx pgx.Tx, at time.Time) (signals.Snapshot, bool, error) {
		gateAt = append(gateAt, at)
		return read(ctx, tx, at)
	}
	applyThrough(t, pool, lt.admission, "signals", "fire-as-the-clock-steps-back", intake.SignalDeadline{At: committed.Due, Fence: committed.Fence})
	if !stepped.Load() {
		t.Fatal("the firing's check (deadlineRuns) read no clock, so the clock never stepped back across 12:25:00")
	}
	if !slices.EqualFunc(gateAt, []time.Time{committed.Due}, time.Time.Equal) {
		t.Errorf("the firing's pass read its gate at %v, want once at 12:25:00, the deadline's moment, though the clock stepped back to 12:24:59", gateAt)
	}
	if got := openedWord(t, pool, gateQueued); got != "the trees open of [ACME-301] are [ACME-301]" {
		t.Errorf("after the firing of the deadline committed at 12:25:00 (fence %d), the clock stepped back to 12:24:59 before its gate: %s, want the root started by the deadline's pass",
			committed.Fence, got)
	}
}

// calledFrom says whether the admission's method name is among the callers of the function that
// calls it, so a test's clock can step at one reader's read.
func calledFrom(name string) bool {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".(*Admission)."+name) {
			return true
		}
		if !more {
			return false
		}
	}
}

// S5: the store keeps the deadline to the microsecond. A limit of 2.0000000001 hours on the
// queue's wait, ten decimal digits, puts the crossing of a pull request that entered the queue at
// 10:10 at 12:10:00.00000036, between two microseconds. The deadline committed and the one armed
// are that crossing rounded up, 12:10:00.000001, so a pass that changes nothing leaves it, its
// fence among it, and its firing names the committed deadline and runs its pass. Armed at the
// crossing itself, the firing would name a moment the store does not hold, and be stale.
func TestSignalDeadlineIsKeptToTheMicrosecondTheStoreKeeps(t *testing.T) {
	pool := migratedPool(t)
	lt := newLiveTest(t, 2, nil, on(map[string]float64{signals.Queue: 2.0000000001}))
	lt.boot(t, pool, fixedNow.Add(-7*time.Hour), "acme-owner@example.invalid")
	lt.queued(t, pool, 7, clockAt(10, 10, 0), time.Time{})
	want := clockAt(12, 10, 0).Add(time.Microsecond)
	committed := committedDeadline(t, pool)
	if !committed.Set || !committed.Due.Equal(want) {
		t.Errorf("the committed deadline is %+v, want %s, the crossing at 12:10:00.00000036 rounded up to the microsecond",
			committed, want.Format(time.RFC3339Nano))
	}
	if armed, _ := lt.lastArmed(); armed != committed {
		t.Errorf("the deadline armed is %+v, want the committed %+v", armed, committed)
	}
	lt.resume(t, pool, "resume-under-the-queue")
	if got := committedDeadline(t, pool); got != committed {
		t.Errorf("after a pass that changes nothing the committed deadline is %+v, want %+v as it stood", got, committed)
	}
	armed, _ := lt.lastArmed()
	lt.at(armed.Due)
	passes := lt.passCount()
	applyThrough(t, pool, lt.admission, "signals", "fire-between-two-microseconds", intake.SignalDeadline{At: armed.Due, Fence: armed.Fence})
	if got := lt.passesFrom(passes); !slices.Equal(got, []signals.PassKind{signals.PassDeadline}) {
		t.Errorf("the firing of the deadline armed at %s (fence %d) ran the passes %v, want its deadline's", armed.Due.Format(time.RFC3339Nano), armed.Fence, got)
	}
}
