package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// countedLog is a fake Dispatch global log that keeps every read asked of it, after and limit,
// and fails the reads fails answers true for.
type countedLog struct {
	read  func(context.Context, int64, int) ([]json.RawMessage, error)
	fails func(after int64, limit int) bool

	mu    sync.Mutex
	reads [][2]int64
}

func (l *countedLog) log(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
	l.mu.Lock()
	l.reads = append(l.reads, [2]int64{after, int64(limit)})
	l.mu.Unlock()
	if l.fails != nil && l.fails(after, limit) {
		return nil, fmt.Errorf("Dispatch answered 503 for the page of its log after event %d", after)
	}
	return l.read(ctx, after, limit)
}

// asked is every read made so far.
func (l *countedLog) asked() [][2]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([][2]int64(nil), l.reads...)
}

// Every unreadable run a pass meets is noted and passed in that pass, so the runs' bounds run at
// once, not one after another: with events 5, 8, 11, 14, 17 and 20 unreadable, each its own run,
// and a bound of four tries and a second, the first try of the last run comes before any run is
// given up, the gap closes with all six given up, and the events between them apply.
func TestUnreadableRunsOfOnePassAreGivenUpTogether(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 4, time.Second
	losePastThree(t, r, seqWrites())
	for id := int64(10); id <= 25; id++ {
		r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
	}
	runs := []*brokenLog{}
	for _, id := range []int64{5, 8, 11, 14, 17, 20} {
		runs = append(runs, &brokenLog{h: r.h, from: id, to: id})
	}
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		for _, run := range runs {
			if _, err := run.read(ctx, after, limit); err != nil {
				return nil, err
			}
		}
		return r.h.log(ctx, after, limit)
	}
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	var records, givenUp int
	var lastFirstTry, firstGiveUp time.Time
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(given_up_at), max(first_failed_at), min(given_up_at) from intake_failures
		where consumer = $1 and origin = 'repair' and stored_at = $2`, r.name, unreadAt).Scan(&records, &givenUp, &lastFirstTry, &firstGiveUp); err != nil {
		t.Fatal(err)
	}
	if records != 6 || givenUp != 6 || !lastFirstTry.Before(firstGiveUp) {
		t.Fatalf("%d run records, %d given up, the last first try at %s and the first give-up at %s; want six given up, every first try before any give-up",
			records, givenUp, lastFirstTry.Format(time.RFC3339Nano), firstGiveUp.Format(time.RFC3339Nano))
	}
	applied := writeHandlers(t, r.pool)
	for _, id := range []string{"4", "6", "7", "9", "10", "12", "21", "25"} {
		if !strings.Contains(" "+strings.Join(applied, " ")+" ", " "+id+" ") {
			t.Fatalf("applied %v, want event %s among them", applied, id)
		}
	}
}

// A pass of a gap reads on from where the gap's last pass stopped, not from the start: with event 5
// unreadable and a bound of four tries and a second, the passes that try the run again until it is
// given up read the log's first page, after event 0, once in all.
func TestALaterPassOfAGapReadsOnFromWhereTheLastStopped(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 4, time.Second
	losePastThree(t, r, seqWrites())
	broken := &brokenLog{h: r.h, from: 5, to: 5}
	counted := &countedLog{read: broken.read}
	r.spec.ReadDispatchLog = counted.log
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	if got, want := runRecords(t, r), map[string]bool{"dispatch-log:5": true}; !equalRecords(got, want) {
		t.Fatalf("run records = %v, want %v", got, want)
	}
	var fromStart int
	for _, read := range counted.asked() {
		if read == [2]int64{0, repairPage} {
			fromStart++
		}
	}
	if fromStart != 1 {
		t.Fatalf("the log's first page was read %d times, want once: a later pass reads on from where the last stopped", fromStart)
	}
}

// A pass of a Dispatch log that answers no read makes few reads: the halving of the failing page,
// then one read past every event Dispatch holds, which a log that is up answers, before it keeps
// the gap; it does not double its way up through ids no event has.
func TestAFullOutageMakesFewReadsAPass(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	losePastThree(t, r, seqWrites())
	counted := &countedLog{read: r.h.log, fails: func(int64, int) bool { return true }}
	r.spec.ReadDispatchLog = counted.log
	defer runConsumers(t, r.open(t), seqWrites())()
	const failed = "intake: coverage repair failed; the gap remains open and the repair is tried again"
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 20*time.Millisecond, "three passes failed", func() bool {
		return strings.Count(r.logs.String(), failed) >= 3
	})
	// A pass starts with the whole page after event 0, the repair's start here.
	var passes [][][2]int64
	for _, read := range counted.asked() {
		if read == [2]int64{0, repairPage} {
			passes = append(passes, nil)
		}
		if len(passes) > 0 {
			passes[len(passes)-1] = append(passes[len(passes)-1], read)
		}
	}
	halving := 0
	for limit := repairPage; limit >= 1; limit /= 2 {
		halving++
	}
	if len(passes) < 3 {
		t.Fatalf("%d passes started, want at least three", len(passes))
	}
	for i, pass := range passes[:len(passes)-1] {
		if len(pass) > halving+1 {
			t.Fatalf("pass %d made %d reads, want at most %d: the halving and one read past every event; its reads %v", i+1, len(pass), halving+1, pass)
		}
	}
	if open := openGaps(t, r.pool, r.name); open != 1 {
		t.Fatalf("open gaps = %d, want the gap kept while the log answers nothing", open)
	}
}

// The state names why a Dispatch gap is held and the repair's last error: the log down (no read of
// it answers, past every event either); a run longer than a page only an empty page ends, past the
// first Dispatch event the stream holds after the gap; and such a run when the stream holds no
// Dispatch event past the gap. The record keeps both on the gap's epoch, which the state reads.
func TestTheStateNamesWhyAGapIsHeld(t *testing.T) {
	t.Parallel()
	const far = 1 << 20
	// farOnly fails every read reaching past event 4 that starts below id far, and answers those
	// above it, empty: a log that answers only reads past its end.
	farOnly := func(after int64, limit int) bool { return after < far && after+int64(limit) > 4 }
	for _, row := range []struct {
		name  string
		fails func(after int64, limit int) bool
		// keep is whether the stream keeps event 9 past the gap; with none, the gap's end is
		// unknown.
		keep  bool
		held  record.IntakeGapHeld
		error string
	}{
		{name: "the log down", fails: func(int64, int) bool { return true }, keep: true,
			held: record.IntakeGapHeldLogDown, error: "so the log is taken as down"},
		{name: "a run past the gap's end", fails: farOnly, keep: true,
			held: record.IntakeGapHeldPastGapEnd, error: "event 9 is the first event the stream holds past the gap"},
		{name: "no Dispatch event past the gap", fails: farOnly,
			held: record.IntakeGapHeldNoGapEnd, error: "the stream holds no Dispatch event past the gap"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLossRig(t)
			r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
			r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
			r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
			r.lose(t, r.name, func() uint64 {
				last := r.publishEvents(t, "CAPTURE-3", 4, 9)
				if row.keep {
					return last.Sequence
				}
				return last.Sequence + 1
			})
			counted := &countedLog{read: r.h.log, fails: row.fails}
			r.spec.ReadDispatchLog = counted.log
			consumers := r.open(t)
			defer runConsumers(t, consumers, seqWrites())()
			var gap *record.IntakeGap
			testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the state names the held case", func() bool {
				gap = consumers.Lag(t.Context())[dispatchDurable].Gap
				return gap != nil && gap.Held != ""
			})
			if gap.Held != row.held || !strings.Contains(gap.RepairError, row.error) {
				t.Fatalf("the state's gap is held %q with the repair error %q; want held %q with an error naming %q", gap.Held, gap.RepairError, row.held, row.error)
			}
		})
	}
}
