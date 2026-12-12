package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
		keep bool
		// last is the log's last event, published live, so the stream's newest Dispatch event too
		// (0 for event 9).
		last  int64
		held  record.IntakeGapHeld
		error string
	}{
		{name: "the log down", fails: func(int64, int) bool { return true }, keep: true,
			held: record.IntakeGapHeldLogDown, error: "so the log is taken as down"},
		{name: "a run past the gap's end", fails: func(after int64, limit int) bool { return after < 2600 && after+int64(limit) >= 11 },
			keep: true, last: 2600, held: record.IntakeGapHeldPastGapEnd, error: "event 9 is the first event the stream holds past the gap"},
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
			if row.last != 0 {
				for id := int64(10); id < row.last; id++ {
					r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
				}
				r.h.publish(r.js, row.last, "CAPTURE-3")
			}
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

// A pass applies nothing past the first unreadable run it has not given up: it reads on past the
// run only to note the later runs, and the next pass applies from the run's start, in id order. Event
// 5, an ask opened on CAPTURE-3, cannot be read for 1.5 s; event 6, that ask's answer, and events 7
// to 9 read. Under the production bound the run is not given up, so the ask applies before its answer
// and both before events 7 to 9, the stream's event 9 among them.
func TestARunNotGivenUpHoldsBackTheEventsAfterIt(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec = productionBound(r.spec)
	r.checkpoint(t, r.name, mirroredSeqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 4).Sequence })
	r.lose(t, r.name, func() uint64 {
		publish(t, r.js, "notifications.dispatch.issue.CAPTURE-3.ask.opened", r.h.put(5, "CAPTURE-3", r.h.fixtureEvent("ask-opened.json", 5, "CAPTURE-3")))
		publish(t, r.js, "notifications.dispatch.issue.CAPTURE-3.ask.answered", r.h.put(6, "CAPTURE-3", r.h.fixtureEvent("ask-answered.json", 6, "CAPTURE-3")))
		r.publishEvents(t, "CAPTURE-3", 7, 8)
		return r.publishEvents(t, "CAPTURE-3", 9, 9).Sequence
	})
	readable := time.Now().Add(1500 * time.Millisecond)
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if time.Now().Before(readable) && after < 5 && after+int64(limit) >= 5 {
			return nil, fmt.Errorf("Dispatch answered 500 for a page holding event 5")
		}
		return r.h.log(ctx, after, limit)
	}
	defer runConsumers(t, r.open(t), mirroredSeqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	waitDelivered(t, r.stream, r.name)
	want := []string{"1", "2", "3", "4", "intake.DispatchAskOpened", "intake.DispatchAskClosed", "7", "8", "9"}
	if got := writeHandlers(t, r.pool); !slices.Equal(got, want) {
		t.Fatalf("applied in order %v, want %v: nothing past the unreadable event 5 applies before it", got, want)
	}
}

// A read past every event that answers wrongly makes no run. The read's id varies, so a proxy that
// answers one cached URL past every event does not answer it; and the search reads no further than
// the newest Dispatch event the stream holds, so a proxy that answers every read past every event,
// and fails the rest, is the log down past event 9: no run record, the gap held as `log down`.
func TestAWrongAnswerPastEveryEventIsNoRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// fails is which reads the proxy fails; it answers the rest.
		fails func(after int64, limit int) bool
		// keep is whether the stream keeps event 9 past the gap; with none, no read is capped.
		keep bool
	}{
		{name: "every read past every event answers", fails: func(after int64, _ int) bool { return after < pastEveryEvent }, keep: true},
		{name: "one cached read past every event answers", fails: func(after int64, _ int) bool { return after != pastEveryEvent }},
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
			const failed = "intake: coverage repair failed; the gap remains open and the repair is tried again"
			testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 20*time.Millisecond, "three passes failed", func() bool {
				return strings.Count(r.logs.String(), failed) >= 3
			})
			if got := runRecords(t, r); len(got) != 0 {
				t.Fatalf("run records = %v, want none: the reads failed but the wrong one", got)
			}
			gap := consumers.Lag(t.Context())[dispatchDurable].Gap
			if gap == nil || gap.Held != record.IntakeGapHeldLogDown {
				t.Fatalf("the state's gap = %+v, want it held as the log down", gap)
			}
		})
	}
}

// A page read again after a pass failed partway through it counts its events once in the gap's
// note. Event 5 does not decode and is given up, event 6 was created before the window and is held
// back, and the give-up of event 7, which does not decode either, fails once to be written (a
// planted fault): the next pass reads the page again, and the note counts 2 given up and 1 held
// back, not 3 and 2.
func TestAPageReadAgainCountsItsEventsOnce(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec = productionBound(r.spec)
	r.spec.NakDelay, r.spec.NakDelayCap = 20*time.Millisecond, 50*time.Millisecond
	losePastThree(t, r, seqWrites())
	r.h.put(5, "CAPTURE-3", undecodableIssueEvent(5))
	r.h.put(6, "CAPTURE-3", r.h.issueEvent(6, "CAPTURE-3", time.Now().Add(-2*dispatchReorderWindow)))
	r.h.put(7, "CAPTURE-3", undecodableIssueEvent(7))
	if _, err := r.pool.Exec(t.Context(), `create sequence planted_fault;
		create function planted_fault() returns trigger language plpgsql as $$
		begin
			if nextval('planted_fault') = 1 then
				raise exception 'planted fault: the first write of event 7''s record fails';
			end if;
			return new;
		end $$;
		create trigger planted_fault before insert on intake_failures for each row
			when (new.origin = 'repair' and new.stream_seq = 7) execute function planted_fault();`); err != nil {
		t.Fatalf("plant the fault: %v", err)
	}
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.WithinPolling(t, testwait.Bounded(t, 20*time.Second, 5*time.Second), 50*time.Millisecond, "the gap closed", func() bool {
		return openGaps(t, r.pool, r.name) == 0
	})
	var writes int64
	if err := r.pool.QueryRow(t.Context(), `select last_value from planted_fault`).Scan(&writes); err != nil || writes < 2 {
		t.Fatalf("event 7's record was written %d times (%v), want the planted failure and a write after it", writes, err)
	}
	note, givenUp := latestGap(t, r.pool, r.name)
	if !givenUp || !strings.Contains(note, ", 2 given up") || !strings.Contains(note, ", 1 created before the window, not applied") {
		t.Fatalf("the gap closed with note %q, given up %t; want 2 given up and 1 created before the window, each counted once", note, givenUp)
	}
}
