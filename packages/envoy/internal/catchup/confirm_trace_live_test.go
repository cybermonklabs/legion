//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type traceTimes struct {
	life, margin, readEvery, retry time.Duration
}

func (tt traceTimes) wait() time.Duration  { return tt.life + tt.margin }
func (tt traceTimes) slack() time.Duration { return tt.readEvery + tt.retry }

type confirmationTrace struct {
	t              *testing.T
	r              *rig
	times          traceTimes
	checker        *recordTraceChecker
	start          time.Time
	logs           [2]*confirmationLog
	firstRecord    atomic.Bool
	a, b           *replica
	mu             sync.Mutex
	heldSeq        uint64
	hold           <-chan struct{}
	fail           [2]atomic.Bool
	noRecordB      atomic.Bool
	releaseB       chan struct{}
	parkA          atomic.Bool
	releaseA       chan struct{}
	wallA          atomic.Int64
	dials          [2]recorder[leaseSocket]
	holdRecordSeq  atomic.Uint64
	heldRecord     chan listenerwire.CatchupVisibilityConfirmation
	publishRelease chan struct{}
}

func newConfirmationTrace(t *testing.T, times traceTimes) *confirmationTrace {
	r := newRig(t, rigConfig{})
	r.cluster.Callout().SetSendingLife(times.life)
	c := &confirmationTrace{t: t, r: r, times: times, checker: newRecordTraceChecker(t, times.life, times.margin, times.readEvery, times.retry), start: time.Now(),
		logs: [2]*confirmationLog{{}, {}}, releaseA: make(chan struct{}), releaseB: make(chan struct{}), heldRecord: make(chan listenerwire.CatchupVisibilityConfirmation, 1), publishRelease: make(chan struct{})}
	for i, name := range []string{"a", "b"} {
		h := c.logs[i].hooks(catchup.Hooks{})
		h.SendingLife, h.ConfirmMargin = times.life, times.margin
		h.PassReadFails = func(context.Context) error {
			if c.fail[i].Load() {
				return errors.New("the trace fails only this pass-subject read")
			}
			return nil
		}
		h.HoldPassAnswer = func(ctx context.Context, seq uint64) {
			c.mu.Lock()
			hold := c.hold
			held := c.heldSeq != 0 && seq >= c.heldSeq
			c.mu.Unlock()
			if held {
				select {
				case <-hold:
				case <-ctx.Done():
				}
			}
		}
		h.PassReadAnswered = func(before string, seq uint64, after string, at time.Time) {
			c.logs[i].reads.add(confirmationReadEvent{before, after, seq, at})
			c.checker.add(traceEvent{kind: traceRead, replica: name, before: before, after: after, seq: seq, at: at})
		}
		h.RecordStored = func(started, published, acked time.Time, seq uint64, record listenerwire.CatchupVisibilityConfirmation, err error) {
			c.logs[i].stores.add(confirmationStoreEvent{started, published, acked, seq, record, err})
			kind := traceRecord
			if err != nil {
				kind = traceRecordFailed
			}
			c.checker.add(traceEvent{kind: kind, replica: name, started: started, published: published, at: acked, seq: seq, record: record})
			if err == nil && c.firstRecord.CompareAndSwap(false, true) {
				c.t.Logf("U_EVENT first_record %.6f", acked.Sub(c.start).Seconds())
			}
			if i == 0 && err == nil && record.Confirmed == c.holdRecordSeq.Load() {
				c.t.Logf("U_EVENT A_lower_record %.6f", acked.Sub(c.start).Seconds())
			}
		}
		h.ConfirmTry = func(started time.Time, done bool) {
			kind := traceTryStart
			if done {
				kind = traceTryDone
			}
			c.checker.add(traceEvent{kind: kind, replica: name, started: started, at: time.Now()})
		}
		decided := func(record listenerwire.CatchupVisibilityConfirmation) {
			c.checker.add(traceEvent{kind: traceTryDecided, replica: name, record: record, at: time.Now()})
		}
		h.HoldRecordPublish = func(_ context.Context, record listenerwire.CatchupVisibilityConfirmation) { decided(record) }
		h.SocketDialed = func(connection string, at time.Time) { c.dials[i].add(leaseSocket{connection, at}) }
		h.PinnedEnded = func(cause string) {
			if cause != "planned" {
				c.t.Errorf("case (u): replica %s's pinned connection ended by %s, an end the trace does not make", name, cause)
			}
		}
		if i == 1 {
			h.WriterTurn = func(ctx context.Context) {
				if c.noRecordB.Load() {
					select {
					case <-c.releaseB:
					case <-ctx.Done():
					}
				}
			}
		}
		if i == 0 {
			park := func(ctx context.Context) {
				if c.parkA.Load() {
					select {
					case <-c.releaseA:
					case <-ctx.Done():
					}
				}
			}
			h.PassReading, h.WriterTurn = park, park
			h.HoldRecordPublish = func(ctx context.Context, record listenerwire.CatchupVisibilityConfirmation) {
				decided(record)
				if record.Confirmed != c.holdRecordSeq.Load() {
					return
				}
				c.heldRecord <- record
				select {
				case <-c.publishRelease:
				case <-ctx.Done():
				}
			}
		}
		config := replicaConfig{hooks: h, configure: func(cfg *catchup.Config) { catchup.SetConfirmReadSlack(cfg, times.readEvery, times.retry) }}
		if i == 0 {
			config.now = func() time.Time { return time.Now().Add(time.Duration(c.wallA.Load())) }
		}
		a := r.start(name, i, config)
		if i == 0 {
			c.a = a
		} else {
			c.b = a
		}
	}
	return c
}

func (c *confirmationTrace) event(name string) time.Time {
	c.t.Helper()
	at := time.Now()
	c.t.Logf("U_EVENT %s %.6f", name, at.Sub(c.start).Seconds())
	if c.checker.breached() {
		c.t.Fatalf("case (u) stopped at schedule event %s after the first trace breach", name)
	}
	return at
}

func (c *confirmationTrace) until(at time.Time, why string) {
	c.t.Helper()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(max(0, time.Until(at)))
	defer timer.Stop()
	ctx := testnats.Context(c.t)
	for {
		if c.checker.breached() {
			c.t.Fatal("case (u) stopped at the first trace breach")
		}
		select {
		case <-timer.C:
			return
		case <-ticker.C:
		case <-ctx.Done():
			c.t.Fatalf("case (u) ended while %s", why)
		}
	}
}

func (c *confirmationTrace) copy(name string, lines []listenerwire.CatchupPassProject) uint64 {
	c.t.Helper()
	c.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: slices.Clone(lines)})
	seq, identity := c.r.writer.LastCopy(), c.r.writer.ControlIdentity()
	msg, err := (&bus.Client{Conn: c.r.operator}).MessageAt(testnats.Context(c.t), native.ControlStream, seq)
	if err != nil {
		c.t.Fatal(err)
	}
	at := c.event(name)
	c.checker.add(traceEvent{kind: traceCopy, identity: identity, seq: seq, at: at, stored: msg.Time, lines: slices.Clone(lines)})
	return seq
}

func (c *confirmationTrace) bothRead(seq uint64) [2]confirmationReadEvent {
	c.t.Helper()
	identity := c.r.writer.ControlIdentity()
	return [2]confirmationReadEvent{c.logs[0].read(c.t, identity, seq), c.logs[1].read(c.t, identity, seq)}
}

func (c *confirmationTrace) confirmed(seq uint64) confirmationStoreEvent {
	c.t.Helper()
	identity := c.r.writer.ControlIdentity()
	return testwait.Until(c.t, fmt.Sprintf("a trace record of copy %d of %s or later", seq, identity), func() (confirmationStoreEvent, bool) {
		if c.checker.breached() {
			c.t.Fatal("case (u) stopped at its first trace breach")
		}
		for _, log := range c.logs {
			for _, event := range log.stores.all() {
				if event.err == nil && event.record.StreamID == identity && event.record.Confirmed >= seq {
					return event, true
				}
			}
		}
		return confirmationStoreEvent{}, false
	})
}

func (c *confirmationTrace) complete() {
	c.t.Helper()
	at := c.event("complete")
	c.checker.add(traceEvent{kind: traceTick, at: at})
	if breaches := checkRecordTrace(c.checker.all(), c.times.life, c.times.margin, c.times.readEvery, c.times.retry); len(breaches) != 0 {
		c.t.Fatalf("the record trace broke its invariants: %v", breaches)
	}
}

func traceLines() []listenerwire.CatchupPassProject {
	lines := []listenerwire.CatchupPassProject{
		line("PP", native.ProjectVisibilityPrivate, 20),
		line("QQ", native.ProjectVisibilityPublic, 20),
		line("RR", native.ProjectVisibilityPrivate, 20),
		line("SS", native.ProjectVisibilityPrivate, 20),
		line("TT", native.ProjectVisibilityPrivate, 20),
	}
	for i := range lines {
		lines[i].FanoutAppliedRevision = new(uint64(10))
	}
	return lines
}

// Case (u)'s copies at intervals from 1 second up to below L + M, four that change no line first,
// with the raises of fanout_applied_revision, and H, a second after the newest of them, whose read
// answers both replicas hold until 2 seconds after its store: the retry is below the hold, the hold
// below the read period, the read slack below the renewal period L/2 and below M, and M below L, as
// in production. Each trace of (u) uses real elapsed time, whole-second values and two serving
// replicas, and each read, publish and acknowledgement is recorded on this test host's clock and
// checked as it happens.
func TestTheRecordFollowsTheFastCopiesAndTheHeldReads(t *testing.T) {
	const hold = 2 * time.Second
	c := newConfirmationTrace(t, traceTimes{life: 9 * time.Second, margin: 5 * time.Second, readEvery: 3 * time.Second, retry: time.Second})
	lines := traceLines()
	start := time.Now()
	for i := range 4 {
		c.until(start.Add(time.Duration(i)*time.Second), "the trace's first four unchanged copies come one second apart")
		c.copy(fmt.Sprintf("fast_%d", i), lines)
	}
	for i := range 4 {
		c.until(time.Now().Add(2*time.Second), "the trace's pass copies come 2 seconds apart, below L + M")
		switch i {
		case 0:
			lines[0].FanoutAppliedRevision = new(uint64(20))
		case 1:
			lines[1].FanoutAppliedRevision = new(uint64(20))
		case 2:
			lines[2].FanoutAppliedRevision = new(uint64(19))
		case 3:
			lines[2].VisibilityRevision = new(uint64(21))
			lines[3].FanoutAppliedRevision, lines[4].FanoutAppliedRevision = new(uint64(20)), new(uint64(20))
		}
		c.copy(fmt.Sprintf("interval_%d", i), lines)
	}
	c.until(time.Now().Add(time.Second), "H follows the newest copy by a second")
	held := make(chan struct{})
	c.mu.Lock()
	c.heldSeq = c.r.streamInfo(native.ControlStream).State.LastSeq + 1
	c.hold = held
	c.mu.Unlock()
	h := c.copy("H", lines)
	hAt := time.Now()
	c.until(hAt.Add(hold), "both read answers of H remain held for the hold")
	close(held)
	readsH := c.bothRead(h)
	for _, read := range readsH {
		if read.at.Before(hAt.Add(hold)) {
			t.Fatalf("H reached a replica before its held answer was released: %s", read.at.Sub(hAt))
		}
	}
	c.until(hAt.Add(c.times.wait()+c.times.slack()), "H's confirmation bound must pass")
	c.confirmed(h)
	c.complete()
}

// Case (u)'s copy G, stored once every earlier renewal's witness has landed at the start of a span
// of 4 seconds, more than the read slack plus the store time, in which no sending connection of
// either replica renews: L/4 is above the span, so such a span comes.
func TestTheRecordFollowsACopyStoredWithNoRenewalDue(t *testing.T) {
	const span = 4 * time.Second
	c := newConfirmationTrace(t, traceTimes{life: 18 * time.Second, margin: 10 * time.Second, readEvery: 2 * time.Second, retry: time.Second})
	lines := traceLines()
	testwait.Until(t, "both replicas to serve on witnessed connections with no sending renewal due in the span", func() (bool, bool) {
		now := time.Now()
		if !catchup.ServingForTest(c.a.service) || !catchup.ServingForTest(c.b.service) {
			return false, false
		}
		for i := range c.dials {
			dials := c.dials[i].all()
			if len(dials) == 0 || dials[len(dials)-1].at.Add(c.times.life/2).Before(now.Add(span)) {
				return false, false
			}
		}
		return true, true
	})
	g := c.copy("G", lines)
	gAt := c.event("G_bound_base")
	c.until(gAt.Add(c.times.wait()+c.times.slack()+time.Second), "G's confirmation bound must pass")
	c.confirmed(g)
	c.complete()
}

// Case (u)'s span of 4 seconds, more than the read slack plus the store time, beginning after both
// replicas read a copy X and ending within L + M of X's store, in which both replicas' reads of the
// pass subject fail, with X2 stored inside it; then ENVOY_CONTROL refuses stores until 2 seconds
// past X2's bound at the later replica, when the test frees room.
func TestTheRecordFollowsCopiesAcrossFailedReadsAndARefusedStore(t *testing.T) {
	const fails = 4 * time.Second
	c := newConfirmationTrace(t, traceTimes{life: 9 * time.Second, margin: 5 * time.Second, readEvery: 2 * time.Second, retry: time.Second})
	lines := traceLines()
	g := c.copy("G", lines)
	c.until(time.Now().Add(time.Second), "X follows G by a second")
	x := c.copy("X", lines)
	xAt := c.event("X_bound_base")
	c.bothRead(x)
	c.fail[0].Store(true)
	c.fail[1].Store(true)
	failedAt := c.event("reads_fail")
	c.checker.add(traceEvent{kind: traceReadsFail, at: failedAt})
	c.until(failedAt.Add(fails/2), "X2 is stored halfway into the failed-pass-read span")
	x2 := c.copy("X2", lines)
	c.until(failedAt.Add(fails), "both replicas' pass-subject reads fail for the span")
	if time.Since(xAt) > c.times.wait() {
		t.Fatalf("the failed-read span ended %s after X's store, past L + M %s", time.Since(xAt), c.times.wait())
	}
	c.fail[0].Store(false)
	c.fail[1].Store(false)
	resumedAt := c.event("reads_resume")
	c.checker.add(traceEvent{kind: traceReadsResume, at: resumedAt})
	x2Reads := c.bothRead(x2)
	c.until(xAt.Add(c.times.wait()+c.times.slack()+time.Second), "G's and X's confirmation bounds must pass before the control store fills")
	c.confirmed(g)
	c.confirmed(x)
	fullAt := c.event("control_full")
	c.checker.add(traceEvent{kind: traceFull, at: fullAt})
	free := limitStream(t, c.r, native.ControlStream)
	lastRead := x2Reads[0].at
	if x2Reads[1].at.After(lastRead) {
		lastRead = x2Reads[1].at
	}
	c.until(lastRead.Add(c.times.wait()+c.times.slack()+2*time.Second), "control stores stay refused until two seconds past X2's bound at the later replica")
	free()
	roomAt := c.event("room_frees")
	c.checker.add(traceEvent{kind: traceRoom, at: roomAt})
	c.confirmed(x2)
	c.complete()
}

// Case (u)'s held publish: A's record of K1, after its read of the newest record, waits until B's
// record of K2 is acknowledged; A then makes no read and no store until 4 seconds, more than the
// read slack plus the store time, after its record lands, while B's reads of the pass subject fail
// from a second before the release until then, and the test stores no copy.
func TestTheRecordFollowsAHeldPublishOfALowerRecord(t *testing.T) {
	const quiet = 4 * time.Second
	c := newConfirmationTrace(t, traceTimes{life: 9 * time.Second, margin: 5 * time.Second, readEvery: 2 * time.Second, retry: time.Second})
	lines := traceLines()
	c.noRecordB.Store(true)
	k1 := c.copy("K1", lines)
	c.holdRecordSeq.Store(k1)
	c.until(time.Now().Add(time.Second), "K2 follows K1 by a second")
	k2 := c.copy("K2", lines)
	c.bothRead(k2)
	testwait.Until(t, "A's record publish of K1 to wait after its newest-record read", func() (bool, bool) {
		select {
		case <-c.heldRecord:
			return true, true
		default:
			if c.checker.breached() {
				t.Fatal("case (u) stopped at the first trace breach")
			}
			return false, false
		}
	})
	c.noRecordB.Store(false)
	close(c.releaseB)
	testwait.Until(t, "B's acknowledged record of K2", func() (bool, bool) {
		if c.checker.breached() {
			t.Fatal("case (u) stopped at the first trace breach")
		}
		for _, event := range c.logs[1].stores.all() {
			if event.err == nil && event.record.StreamID == c.r.writer.ControlIdentity() && event.record.Confirmed >= k2 {
				return true, true
			}
		}
		return false, false
	})
	c.fail[1].Store(true)
	c.event("B_reads_fail_before_A_release")
	c.until(time.Now().Add(time.Second), "B's pass reads fail from a second before A's lower publish is released")
	c.parkA.Store(true)
	close(c.publishRelease)
	aRecord := c.logs[0].confirmed(t, c.r.writer.ControlIdentity(), k1)
	aRecordAt := c.event("A_lower_record")
	c.until(aRecord.acked.Add(quiet), "A makes no read or store and B's pass reads fail after A's lower record")
	c.fail[1].Store(false)
	c.parkA.Store(false)
	close(c.releaseA)
	c.event("A_resumes")
	if aRecordAt.Before(aRecord.acked) {
		t.Fatal("the lower-record schedule marker precedes its acknowledgement")
	}
	c.until(time.Now().Add(c.times.slack()+time.Second), "the lower record's bound passes")
	c.confirmed(k2)
	c.complete()
}

// Case (u)'s forward step of A's wall clock by 270 seconds, more than L + M, while its wait for W
// runs; then an in-place restore of ENVOY_CONTROL with the replicas running and no writer hold, a
// copy every 2 seconds under the new identity until a record names it at a sequence that neither
// replica read under the old identity, and the trace goes on for L + M plus the read slack plus the
// store time past each replica's first read under the new identity.
func TestTheRecordFollowsAClockStepAndARestore(t *testing.T) {
	c := newConfirmationTrace(t, traceTimes{life: 7 * time.Second, margin: 4 * time.Second, readEvery: 2 * time.Second, retry: time.Second})
	lines := traceLines()
	w := c.copy("W", lines)
	readsW := c.bothRead(w)
	c.until(readsW[0].at.Add(c.times.wait()/2), "A's wall clock steps halfway into its wait for W")
	c.wallA.Store(int64(270 * time.Second))
	c.event("clock_step")
	c.confirmed(w)

	archive := controlArchive(t, c.r)
	previous := c.r.writer.ControlIdentity()
	restoreStreamFrom(t, c.r, native.ControlStream, archive)
	c.r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{RecoveryID: "confirmation-trace-restore", PreviousStreamID: previous, StreamID: "confirmation-trace-restored", RestoredThrough: c.r.streamInfo(native.ControlStream).State.LastSeq})
	restoredAt := c.event("restore")
	c.checker.add(traceEvent{kind: traceRestore, identity: c.r.writer.ControlIdentity(), at: restoredAt})
	oldHigh := uint64(0)
	for _, event := range c.checker.all() {
		if event.kind == traceRead && event.before == previous {
			oldHigh = max(oldHigh, event.seq)
		}
	}
	var firstReads [2]confirmationReadEvent
	var confirmed confirmationStoreEvent
	for i := 0; ; i++ {
		seq := c.copy(fmt.Sprintf("restored_%d", i), lines)
		reads := c.bothRead(seq)
		if i == 0 {
			firstReads = reads
		}
		for _, log := range c.logs {
			for _, stored := range log.stores.all() {
				if stored.err == nil && stored.record.StreamID == c.r.writer.ControlIdentity() && stored.record.Confirmed > oldHigh {
					confirmed = stored
				}
			}
		}
		if confirmed.seq != 0 {
			latestFirst := firstReads[0].at
			if firstReads[1].at.After(latestFirst) {
				latestFirst = firstReads[1].at
			}
			c.until(latestFirst.Add(c.times.wait()+c.times.slack()+confirmed.acked.Sub(confirmed.started)), "the trace continues through both replicas' new-identity confirmation bounds")
			break
		}
		c.until(time.Now().Add(2*time.Second), "new-identity pass copies continue every two seconds")
	}
	c.complete()
}
