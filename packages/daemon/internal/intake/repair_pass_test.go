package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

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
// first Dispatch event the stream holds after the gap; such a run when the stream holds no Dispatch
// event past the gap; and a run only an empty page ends past the newest Dispatch event the stream
// holds past the gap, which waits for the outbox. The newest is the largest id the stream holds
// there, not its last message's: in the out-of-order tail, the stream holds event 2600 and then
// event 2590, and a run through event 2600 is a run past the gap's end, not past the newest. The
// record keeps both on the gap's epoch, which the state reads.
func TestTheStateNamesWhyAGapIsHeld(t *testing.T) {
	t.Parallel()
	const far = 1 << 16
	// farOnly fails every read reaching past event 4 that starts below id far, and answers those
	// above it, empty: a log that answers only reads past its end.
	farOnly := func(after int64, limit int) bool { return after < far && after+int64(limit) > 4 }
	// covers fails every read reaching an event from first through last.
	covers := func(first, last int64) func(after int64, limit int) bool {
		return func(after int64, limit int) bool { return after < last && after+int64(limit) >= first }
	}
	for _, row := range []struct {
		name  string
		fails func(after int64, limit int) bool
		// keep is whether the stream keeps event 9 past the gap; with none, the gap's end is
		// unknown.
		keep bool
		// logTo is the log's last event, from event 10 (0 for event 9); tail is the events
		// published live after them, in that order.
		logTo int64
		tail  []int64
		held  record.IntakeGapHeld
		error string
	}{
		{name: "the log down", fails: func(int64, int) bool { return true }, keep: true,
			held: record.IntakeGapHeldLogDown, error: "so the log is taken as down"},
		{name: "a run past the gap's end", fails: covers(11, 2600), keep: true, logTo: 2600, tail: []int64{2600},
			held: record.IntakeGapHeldPastGapEnd, error: "event 9 is the first event the stream holds past the gap"},
		{name: "a run past the gap's end in an out-of-order tail", fails: covers(11, 2600), keep: true, logTo: 2600, tail: []int64{2600, 2590},
			held: record.IntakeGapHeldPastGapEnd, error: "event 9 is the first event the stream holds past the gap"},
		{name: "no Dispatch event past the gap", fails: farOnly,
			held: record.IntakeGapHeldNoGapEnd, error: "the stream holds no Dispatch event past the gap"},
		{name: "a run past the stream's newest event", fails: covers(11, 30), keep: true, logTo: 30,
			held: record.IntakeGapHeldPastNewest, error: "waiting for the outbox"},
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
			for id := int64(10); id <= row.logTo; id++ {
				r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", time.Now()))
			}
			for _, id := range row.tail {
				r.h.publish(r.js, id, "CAPTURE-3")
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

// A read past every event that answers wrongly makes no run, and costs few reads. The read's id
// varies, so a proxy that answers one cached URL past every event does not answer it: the pass ends
// at that read, after the halving. And the search reads no further than 2^20 ids past the newest
// Dispatch event the stream holds past the gap (event 9) or past the read's start, so a proxy that
// answers every read past every event, and fails the rest, is the log down after 22 doubling reads:
// no run record, the gap held as `log down`.
func TestAWrongAnswerPastEveryEventIsNoRun(t *testing.T) {
	t.Parallel()
	halving := 0
	for limit := repairPage; limit >= 1; limit /= 2 {
		halving++
	}
	for _, row := range []struct {
		name string
		// fails is which reads the proxy fails; it answers the rest.
		fails func(after int64, limit int) bool
		// keep is whether the stream keeps event 9 past the gap; with none, the newest is none.
		keep bool
		// reads is the most reads a pass may make: the halving, the read past every event, and the
		// doubling's reads, 1, 2, 4 … 2^20 and the bound.
		reads int
	}{
		{name: "every read past every event answers", fails: func(after int64, _ int) bool { return after < pastEveryEvent }, keep: true,
			reads: halving + 1 + 22},
		{name: "one cached read past every event answers", fails: func(after int64, _ int) bool { return after != pastEveryEvent },
			reads: halving + 1},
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
			// A pass starts with the whole page after event 0, the repair's start here.
			var passes []int
			for _, read := range counted.asked() {
				if read == [2]int64{0, repairPage} {
					passes = append(passes, 0)
				}
				if len(passes) > 0 {
					passes[len(passes)-1]++
				}
			}
			if len(passes) < 3 {
				t.Fatalf("%d passes started, want at least three", len(passes))
			}
			for i, reads := range passes[:len(passes)-1] {
				if reads > row.reads {
					t.Fatalf("pass %d made %d reads, want at most %d; reads per pass %v", i+1, reads, row.reads, passes)
				}
			}
		})
	}
}

// failingStream is the stream with its message reads, of a message by its sequence or of a
// subject's last, failing while fail is set.
type failingStream struct {
	jetstream.Stream
	fail *atomic.Bool
}

func (s failingStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if s.fail.Load() {
		return nil, errors.New("nats: timeout")
	}
	return s.Stream.GetMsg(ctx, seq, opts...)
}

func (s failingStream) GetLastMsgForSubject(ctx context.Context, subject string) (*jetstream.RawStreamMsg, error) {
	if s.fail.Load() {
		return nil, errors.New("nats: timeout")
	}
	return s.Stream.GetLastMsgForSubject(ctx, subject)
}

// A read of the newest Dispatch event the stream holds past the gap that fails fails the pass with
// its error named, and gives up nothing: it never reads as a stream that holds no event, which
// would turn the check of a run's end past it off. Events 5 to 30, the log's last, cannot be read,
// and the stream's message reads fail from the read that measures the run on.
func TestAFailedReadOfTheStreamsNewestEventFailsThePass(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec.GiveUpDeliveries, r.spec.GiveUpAfter = 1, time.Nanosecond
	now := time.Now()
	for id := int64(1); id <= 30; id++ {
		r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", now))
	}
	var fail atomic.Bool
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if after < 30 && after+int64(limit) >= 5 {
			if after == 4 && limit == 1 {
				fail.Store(true)
			}
			return nil, fmt.Errorf("Dispatch answered 503 for the page of its log after event %d", after)
		}
		return r.h.log(ctx, after, limit)
	}
	consumers := r.open(t)
	consumers.stream = failingStream{Stream: consumers.stream, fail: &fail}
	filters := []string{"notifications.dispatch.issue.>"}
	epoch := record.IntakeEpoch{Consumer: r.name, Epoch: 1, StartSeq: 1, CheckpointDispatchID: 3, CheckpointTime: now.Add(-time.Minute), Filters: filters,
		Gap: &record.IntakeGap{From: 1, To: 1, Reason: record.IntakeGapRetention, Filters: filters}}
	_, err := consumers.repairDispatch(t.Context(), epoch, &repairProgress{}, []Handler{seqWrites()})
	if err == nil || !strings.Contains(err.Error(), "read the Dispatch messages the stream holds past the gap") || !strings.Contains(err.Error(), "nats: timeout") {
		t.Fatalf("the pass answered %v, want it failed naming the read of the stream's messages and its error", err)
	}
	if got := runRecords(t, r); len(got) != 0 {
		t.Fatalf("run records = %v, want none: the pass failed before it measured the run", got)
	}
}

// A known run noted again in a pass that fails partway is noted again whole on the next pass, and
// the runs found inside it before the failure are not kept beside it: each run counts one try a
// pass. Pass 1 notes the run 11-20 past the first pending run, event 5. In pass 2 only events 11
// and 12 of it, and event 15, cannot be read, and the read past every event fails after its second
// answer, so the noting of 11-20 finds 11-12 and then fails at event 15. Pass 3 notes 11-20 again:
// the record of 11-12 holds two tries, one for each of passes 2 and 3.
func TestARunNotedAgainCountsOneTryAPass(t *testing.T) {
	t.Parallel()
	r := newLossRig(t)
	r.spec = productionBound(r.spec)
	now := time.Now()
	for id := int64(1); id <= 30; id++ {
		r.h.put(id, "CAPTURE-3", r.h.issueEvent(id, "CAPTURE-3", now))
	}
	var phase, pastEvery atomic.Int32
	unreadable := func(id int64) bool {
		if phase.Load() == 1 {
			return id == 5 || id >= 11 && id <= 20
		}
		return id == 5 || id == 11 || id == 12 || id == 15
	}
	r.spec.ReadDispatchLog = func(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
		if after >= pastEveryEvent {
			if phase.Load() == 2 && pastEvery.Add(1) > 2 {
				return nil, errors.New("Dispatch answered 503 for the page of its log past every event")
			}
			return r.h.log(ctx, after, limit)
		}
		for id := after + 1; id <= min(after+int64(limit), 30); id++ {
			if unreadable(id) {
				return nil, fmt.Errorf("Dispatch answered 503 for the page of its log after event %d", after)
			}
		}
		return r.h.log(ctx, after, limit)
	}
	consumers := r.open(t)
	filters := []string{"notifications.dispatch.issue.>"}
	epoch := record.IntakeEpoch{Consumer: r.name, Epoch: 1, StartSeq: 1, CheckpointDispatchID: 3, CheckpointTime: now.Add(-time.Minute), Filters: filters,
		Gap: &record.IntakeGap{From: 1, To: 1, Reason: record.IntakeGapRetention, Filters: filters}}
	progress := &repairProgress{}
	for pass := int32(1); pass <= 3; pass++ {
		phase.Store(pass)
		_, err := consumers.repairDispatch(t.Context(), epoch, progress, []Handler{seqWrites()})
		if pending := new(pendingRunsError); pass != 2 && !errors.As(err, pending) {
			t.Fatalf("pass %d answered %v, want runs left pending", pass, err)
		}
		if pass == 2 && (err == nil || !strings.Contains(err.Error(), "so the log is taken as down")) {
			t.Fatalf("pass 2 answered %v, want it failed at event 15 as the log down", err)
		}
	}
	var tries int
	if err := r.pool.QueryRow(t.Context(), `select deliveries from intake_failures
		where consumer = $1 and origin = 'repair' and stream_seq = 12 and stored_at = $2`, r.name, unreadAt).Scan(&tries); err != nil {
		t.Fatalf("read the record of the run 11-12: %v", err)
	}
	if tries != 2 {
		t.Fatalf("the run 11-12's record holds %d tries, want 2: one for each pass that noted it", tries)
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
