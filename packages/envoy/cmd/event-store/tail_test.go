//go:build unix

package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// A tail restart that reads the stream's last sequence while a stream restore is still loading:
// the restart sees L = 5, the restore then appends 2,000 more of its messages, and only then does
// the first new message arrive. The new message must be stored within two steps of each loop,
// newest first, not after the tail has read the whole restored block forward. Once L stops
// growing by more than one batch between two of the tail's reads, the tail reads forward again.
func TestATailRestartFollowsARestoreStillLoading(t *testing.T) {
	const bound = 2
	ctx := context.Background()
	r := newRig(t, "restore-loading", "first", "second")
	r.publish(names("old", 1, 5)...)
	at5 := r.snapshot()
	r.publish(names("old", 6, 300)...)
	w := stepWriter(t, r.js, r.url, defaultTiming(), r.a, r.b)
	var inserts []insertPoint
	w.hooks.beforeInsert = func(_ context.Context, at insertPoint) {
		if at.table == "bus" {
			inserts = append(inserts, at)
		}
	}
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	w.setupDue = false
	if v := w.view(); !v.tail.running || v.tail.q != 300 || v.p != 0 {
		t.Fatalf("after setup the tail runs %v at q %d with p %d; want a tail at 300 over p 0: the case judges nothing", v.tail.running, v.tail.q, v.p)
	}
	r.restore(at5)
	if out, err := w.tailRound(ctx); err != nil || !out.restarted {
		t.Fatalf("the tail round after the restore returned %+v, %v; want a restart", out, err)
	}
	if v := w.view(); v.tail.q != 5 || v.reread == nil || v.reread.hi != 5 {
		t.Fatalf("the restart left q %d and the re-read %+v; want both at the L the restore had loaded, 5", v.tail.q, v.reread)
	}
	r.publish(names("restored", 6, 2005)...)
	newSeq := r.publish(names("new", 1, 1)...)[0].seq
	inserts = nil

	// pStep runs roundLoop's next call; a setup that fails leaves the writer not ready.
	pStep := func() {
		if _, err := w.next(ctx); err != nil {
			if !w.view().ready {
				t.Fatal(err)
			}
			t.Logf("p's loop, setup runs next: %v", err)
		}
	}
	steps := 0
	for steps < bound && r.a.raws()["new-1"] == 0 {
		steps++
		if _, err := w.tailRound(ctx); err != nil {
			t.Fatal(err)
		}
		if steps == 1 {
			if v := w.view(); v.tail.q != newSeq || v.reread == nil || v.reread.hi != newSeq {
				t.Errorf("after the first tail round over the loading restore, q is %d and the re-read %+v; want both raised to L %d", v.tail.q, v.reread, newSeq)
			}
		}
		pStep()
	}
	if got := r.a.raws()["new-1"]; got != 1 {
		t.Fatalf("new-1 at %d is not stored after %d steps of each loop (bus inserts %+v); want it stored within %d", newSeq, steps, inserts, bound)
	}
	if len(inserts) == 0 || inserts[len(inserts)-1].loop != loopReread {
		t.Errorf("the bus inserts until new-1 was stored were %+v; want the last one the newest-first re-read's", inserts)
	}

	// The restore no longer grows: the next tail round ends the restart and stores a new message
	// itself, in one insert.
	r.publish(names("new", 2, 2)...)
	inserts = nil
	if out, err := w.tailRound(ctx); err != nil || out.read != 1 {
		t.Fatalf("the tail round after new-2 returned %+v, %v; want it to read new-2", out, err)
	}
	if got := r.a.raws()["new-2"]; got != 1 || len(inserts) != 1 || inserts[0].loop != loopTail {
		t.Fatalf("new-2 is stored %d times with bus inserts %+v; want one tail insert", got, inserts)
	}
}

// A setup catch-up after a filter change: no mark of the old filters is valid, so p starts below
// a backlog of three batches, and the tail started while setup searched the marks stores each new
// message while p's loop is held at its first batch's insert.
func TestTheTailStoresNewMessagesWhileACatchUpAfterAFilterChangeIsHeld(t *testing.T) {
	t.Parallel()
	r := newRig(t, "gaps-1", "first", "second")
	old := r.writer(rigTiming(), captureFilters, r.a, r.b)
	backlog := publishAt(r, gapSubject, "b", 1, 800)
	r.setup(old)
	requireMarked(t, old, r.round(old), 256)
	w := r.writer(rigTiming(), gapFilters(), r.a, r.b)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.hooks.beforeInsert = func(ctx context.Context, at insertPoint) {
		if at.loop == loopRound && at.table == "bus" {
			once.Do(func() { close(held) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	stop := r.serve(w)
	select {
	case <-held:
	case <-time.After(gapWait):
		t.Fatal("p's loop sent no batch insert: the case judges nothing")
	}
	if p := w.view().p; p != 0 {
		t.Fatalf("setup with a filter added started at %d; want 0", p)
	}
	fresh := publishAt(r, gapSubject, "n", 801, 805)
	waitUntil(t, "the new messages stored while p's catch-up is held", gapWait, func() bool {
		return len(unheldOn(r.a, fresh)) == 0 && len(unheldOn(r.b, fresh)) == 0
	})
	if p := w.view().p; p != 0 {
		t.Fatalf("p moved to %d while its loop was held: the case judges nothing", p)
	}
	close(release)
	waitUntil(t, "p's catch-up through the backlog", gapWait, func() bool { return w.view().p == 805 })
	stop()
	r.requireStored("the backlog and the new messages", append(slices.Clone(backlog), fresh...))
}

// A day-old same-id restore: a mark at every sequence above the restore point, so setup searches
// the marks across more than one page of its walk. The tail started at setup stores each new
// message while setup's search is held before the mark at the restore point.
func TestTheTailStoresNewMessagesWhileSetupSearchesTheMarksAboveARestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, "gaps-1", "first", "second")
	old := r.writer(rigTiming(), captureFilters, r.a, r.b)
	publishAt(r, gapSubject, "old", 1, 100)
	r.setup(old)
	requireMarked(t, old, r.round(old), 100)
	snapshot := snapshotStream(t, r.nc)
	publishAt(r, gapSubject, "old", 101, 700)
	for range 4 {
		if old.view().p == 700 {
			break
		}
		r.round(old)
	}
	if p := old.view().p; p != 700 {
		t.Fatalf("the writer before the restore is at %d; want 700", p)
	}
	var restorePoint, top *fakeMark
	for _, m := range r.a.marksFinal() {
		switch {
		case m.Writer == old.id && m.Through == 100 && (restorePoint == nil || m.At.After(restorePoint.At)):
			restorePoint = &m
		case m.Writer == old.id && m.Through == 700 && (top == nil || m.At.After(top.At)):
			top = &m
		}
	}
	if restorePoint == nil || top == nil {
		t.Fatal("the writer left no mark at 100 or at 700")
	}
	var day []fakeRow
	for seq := uint64(101); seq <= 700; seq++ {
		msg, err := r.js.GetMsg(streamName, seq)
		if err != nil {
			t.Fatal(err)
		}
		day = append(day, fakeMark{Stream: r.key(), Filters: top.Filters, Through: seq, ThroughKey: contractKey(msg.Subject, msg.Time, string(msg.Data)), Created: top.Created, Seen: 700, SeenKey: top.SeenKey, Canaries: top.Canaries, PrevCanaries: top.PrevCanaries, Writer: "an-earlier-writer", At: restorePoint.At.Add(time.Duration(seq) * time.Millisecond)}.row())
	}
	r.a.seed(fakeMarks, day...)
	r.restore(snapshot)
	restored := publishAt(r, gapSubject, "new", 101, 110)
	w := r.writer(rigTiming(), captureFilters, r.a, r.b)
	get := w.stream.get
	searching, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.stream.get = func(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
		if subject == ">" && seq == 100 {
			first := false
			once.Do(func() { first = true; close(searching) })
			if first {
				select {
				case <-release:
				case <-ctx.Done():
					return bus.StoredMessage{}, ctx.Err()
				}
			}
		}
		return get(ctx, subject, seq)
	}
	stop := r.serve(w)
	select {
	case <-searching:
	case <-time.After(gapWait):
		t.Fatal("setup did not reach the mark at the restore point: the case judges nothing")
	}
	fresh := publishAt(r, gapSubject, "fresh", 111, 115)
	waitUntil(t, "the new messages stored while setup searches the marks", gapWait, func() bool {
		return len(unheldOn(r.a, fresh)) == 0 && len(unheldOn(r.b, fresh)) == 0
	})
	if w.view().ready {
		t.Fatal("setup finished while its search was held: the case judges nothing")
	}
	close(release)
	gap := gapOf(r.key(), 101, 700, reasonRestored+endingCountUnknown)
	waitUntil(t, "p's reading of the restored messages", gapWait, func() bool {
		return w.view().p == 115 && slices.Contains(gapRowsOn(r.a), gap)
	})
	stop()
	r.requireStored("the messages the restored stream holds", append(slices.Clone(restored), fresh...))
}

// A tail runs over a backlog of more than eight batches while 128 messages, half a batch, are
// published before each tail round; setup runs twice, as the round loop runs it after a ClickHouse
// error, with the stream unchanged. Each message published must be stored within the bound.
// Control: the same run with no setup.
func TestSetupLeavesARunningTailWhereItIs(t *testing.T) {
	for _, form := range []string{"setups", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, _ := anchorBacklog(t, "setup-tail-"+form, 2600, 2600)
			const iterations = 8
			published := make([][]rigMsg, iterations)
			for i := range iterations {
				published[i] = r.publish(names(fmt.Sprintf("during%d", i), 1, fetchBatch/2)...)
				if form == "setups" && (i == 1 || i == 3) {
					w.mustSetup()
				}
				w.tailNext()
				if err := w.step(); err != nil {
					t.Logf("p's loop: %v", err)
				}
				if j := i - anchorBound + 1; j >= 0 {
					if unstored := unheldOn(r.a, published[j]); len(unstored) > 0 {
						t.Fatalf("published in iteration %d, not stored by the end of iteration %d: %s", j+1, i+1, rigSample(unstored))
					}
				}
			}
			w.catchUp(60)
			r.lacksNone(r.a)
		})
	}
}

// The tail's restart with quorum working: a backlog p = 256 to q = 3000; a same-id restore to
// 2400, well below q, so the tail's anchor changes; new-2401..2500 at the reused sequences. They
// are stored within the bound, and the range the restart jumped over is stored too. Control: the
// same backlog with no anchor change.
func TestTheTailRestartStoresTheNewMessagesFirst(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, at2400 := anchorBacklog(t, "tail-restart-"+form, 2400, 3000)
			var news []rigMsg
			if form == "restored" {
				r.restore(at2400)
				news = r.publish(names("new", 2401, 2500)...)
			} else {
				news = r.publish(names("new", 3001, 3100)...)
			}
			anchorStoredWithin(t, r, w, r.a, news, anchorBound)
			w.catchUp(60)
			r.lacksNone(r.a)
			r.lacksNone(r.b)
		})
	}
}

// anchorQuorumless is the outage without quorum: the second down for the whole case, so rule 7
// stores every row on the first and no mark lands. p stays at 10; the tail, started at the failed
// batch's b = 20, stores 21..600. With restore, the stream is then restored under its id to 300,
// between p and the tail's q, and new-301..400 follow at the reused sequences, inside the range
// the tail's restart jumps over; without it, new-601..700 follow.
func anchorQuorumless(t *testing.T, id string, restore bool) (*rig, *driver, []rigMsg) {
	r := newRig(t, id, "first", "second")
	w := r.driver(rigTiming(), r.a, r.b)
	r.publish(names("m", 1, 10)...)
	w.catchUp(5)
	r.wantRows(fakeBus, 10)
	marks := len(r.storedRows(fakeMarks, 0))
	r.b.down()
	r.publish(names("old", 11, 20)...)
	if out := w.mustRound(); !out.missed || out.read != 10 {
		t.Fatalf("the round with the second down = %+v, want 10 rows read and the quorum missed", out)
	}
	r.publish(names("old", 21, 300)...)
	at300 := r.snapshot()
	r.publish(names("old", 301, 600)...)
	for range 4 {
		w.tailNext()
	}
	if v := w.view(); v.p != 10 || v.tail.q != 600 {
		t.Fatalf("without quorum: p = %d, tail's q = %d, want 10 and 600", v.p, v.tail.q)
	}
	r.wantRows(fakeBus, 10, 10, fetchBatch, fetchBatch, 600-20-2*fetchBatch)
	var news []rigMsg
	if restore {
		r.restore(at300)
		news = r.publish(names("new", 301, 400)...)
	} else {
		news = r.publish(names("new", 601, 700)...)
	}
	t.Cleanup(func() {
		if got := len(r.storedRows(fakeMarks, 0)); got != marks {
			t.Errorf("%d marks landed while the second was down", got-marks)
		}
	})
	return r, w, news
}

// The bound of the cases without quorum: one tail round, at most 10 s apart, then one window of
// the re-read, both well within R1's 60 s.
const anchorQuorumlessBound = 2

// A same-id restore while quorum fails, p < restore point < q, the second never back: the new
// messages at the reused sequences are stored on the first within the bound.
func TestARestoreWhileQuorumFailsStoresTheReusedSequences(t *testing.T) {
	r, w, news := anchorQuorumless(t, "restore-no-quorum", true)
	anchorStoredWithin(t, r, w, r.a, news, anchorQuorumlessBound)
	r.lacksNone(r.a)
}

// The tail's restart with quorum failing across the change, the restore point below the old q:
// the new messages at the reused sequences are stored within the bound. Control: the same outage
// with no anchor change.
func TestTheTailRestartWithoutQuorumStoresTheReusedSequences(t *testing.T) {
	for _, form := range []string{"restored", "control"} {
		t.Run(form, func(t *testing.T) {
			r, w, news := anchorQuorumless(t, "tail-restart-no-quorum-"+form, form == "restored")
			anchorStoredWithin(t, r, w, r.a, news, anchorQuorumlessBound)
			r.lacksNone(r.a)
		})
	}
}

// A long replica outage leaves p a large backlog to read again with quorum once the replica is
// back. While p catches up, the tail must go on storing each new message within R1's bound: it
// never waits on p's catch-up. Each outage's backlog is published as a burst and stored under
// rule 7 before the replica returns, and the bound is asserted for each message published while p
// catches up, the messages a tail that waited on p would hold back. A catch-up shorter than twice
// the bound could not tell the two apart, so the outage is repeated with twice the backlog until
// p's catch-up takes that long. The bound is 2 s, twenty tail paces: at 1 s, 3 of 347 messages
// arrived 14 to 88 ms late in one whole-package run under -race on a heavily loaded host, while a
// tail that waits on p holds each message for the whole catch-up.
func TestTheTailStoresNewMessagesWhileTheCatchUpDrainsALongOutage(t *testing.T) {
	const (
		bound    = 2 * time.Second
		pace     = 25 * time.Millisecond
		attempts = 5
	)
	s := newRig(t, "lag")
	c := newFakeCluster(t)
	first, second := c.replica("first"), c.replica("second")
	clock := newStoreClock()
	tm := lagTiming()
	tm.tailPace = 100 * time.Millisecond
	tm.catchUpRetry = 100 * time.Millisecond
	s.publish("outage-start")
	w := servedWriter(s, tm, clockedProxy(t, first, clock), clockedProxy(t, second, clock))
	waitUntil(t, "a mark over outage-start", 5*time.Second, func() bool {
		v := w.view()
		return v.newest != nil && v.newest.through == s.seq("outage-start")
	})

	backlog := 2000
	for attempt := range attempts {
		began := time.Now()
		second.down()
		outage := publishPaced(s, "down"+strconv.Itoa(attempt), backlog, 0)
		waitUntil(t, "the outage's messages stored under rule 7", 2*time.Minute, func() bool {
			_, unstored := clock.delays(outage)
			return len(unstored) == 0
		})
		firstSeq, lastSeq := s.seq("down"+strconv.Itoa(attempt)+"-0"), s.seq("down"+strconv.Itoa(attempt)+"-"+strconv.Itoa(backlog-1))
		if v := w.view(); v.p >= firstSeq {
			t.Fatalf("p is at %d, past the outage's first message %d: the outage left p no backlog", v.p, firstSeq)
		}
		stored := time.Since(began)

		second.up()
		start := time.Now()
		caughtUp := map[string]time.Time{}
		var last time.Time
		for i := 0; w.view().p < lastSeq && time.Since(start) < 2*time.Minute; i++ {
			raw := "up" + strconv.Itoa(attempt) + "-" + strconv.Itoa(i)
			s.publish(raw)
			last = time.Now()
			caughtUp[raw] = last
			time.Sleep(pace)
		}
		catchUp := time.Since(start)
		waitUntil(t, "every message published while p caught up stored or past its bound", 2*bound, func() bool {
			_, unstored := clock.delays(caughtUp)
			return len(unstored) == 0 || time.Since(last) > bound
		})
		t.Logf("outage %d: %d messages stored under rule 7 within %v; p read them again in %v while %d new ones were published", attempt, backlog, stored.Round(time.Millisecond), catchUp.Round(time.Millisecond), len(caughtUp))

		delays, unstored := clock.delays(caughtUp)
		if late := lateBeyond(delays, unstored, bound); len(late) > 0 {
			t.Fatalf("published while p caught up and stored later than %v: %v", bound, late)
		}
		if catchUp >= 2*bound {
			return
		}
		backlog *= 2
	}
	t.Fatalf("p's catch-up never took twice the bound in %d outages: a tail that waited on p would have stored in time, so this run shows nothing", attempts)
}
