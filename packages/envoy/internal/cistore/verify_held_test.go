package cistore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// verifyHeld is the summary loop's INFO line at a verifyTimeout of a request Dispatch held its
// answer to since the loop's last look (Writer.MarkHeld), in place of the WARN of a request
// unanswered.
const verifyHeld = "checks verify request held; Dispatch read that GitHub still runs a check suite of the head"

// heldLog is what the summary passes of a hold test logged: when each ten-minute ERROR of a request
// still unanswered (verifyStillUnanswered) came, measured from start, and how many lines of a
// request Dispatch held (verifyHeld) there were.
type heldLog struct {
	start    time.Time
	errorsAt []time.Duration
	held     int
}

// pass runs one summary pass of z at now and adds the lines it logged to l. It fails t where either
// line is not at its level, ERROR and INFO.
func (l *heldLog) pass(t *testing.T, z *summarizer, pub *recPub, logger *logging.Logger, logs *logtest.Buffer, now time.Time) {
	t.Helper()
	logged := len(logtest.JSONLines(t, logs.String()))
	z.pass(t.Context(), pub, logger, now.UnixMilli())
	for _, line := range logtest.JSONLines(t, logs.String())[logged:] {
		switch line["msg"] {
		case verifyStillUnanswered:
			if line["level"] != "ERROR" {
				t.Fatalf("at %v the still-unanswered request logged at %v, want ERROR: %+v", now, line["level"], line)
			}
			l.errorsAt = append(l.errorsAt, now.Sub(l.start))
		case verifyHeld:
			if line["level"] != "INFO" {
				t.Fatalf("at %v the held request logged at %v, want INFO: %+v", now, line["level"], line)
			}
			l.held++
		}
	}
}

// holdCached has writer, on the clock of fake, hold request revision of verifyHead read in stream
// (Writer.MarkHeld), and where the hold changed the record waits until s's cache carries it. It
// fails t on an error, and answers whether the hold changed the record.
func holdCached(t *testing.T, writer *Writer, s *Store, fake *clocktest.Fake, revision uint64, stream int64) bool {
	t.Helper()
	changed, err := writer.MarkHeld(context.Background(), verifyHead, revision, stream)
	if err != nil {
		t.Fatalf("at %v Dispatch's hold of request %d: %v", fake.Now(), revision, err)
	}
	if changed {
		stamped := fake.Now().UnixMilli()
		waitHeadCached(t, func(st State) bool { return st.VerifyHeldAt == stamped }, s)
	}
	return changed
}

// A request Dispatch holds its answer to, because GitHub still runs a check suite of the head
// (cireconcile's judgeSuites, Writer.MarkHeld), logs no ERROR however long the hold lasts: the
// loop counts a verifyTimeout towards the ERROR only where Dispatch neither answered nor held the
// request since the loop last looked. Once Dispatch stops holding it, as when Dispatch's reconcile
// is down, ten minutes with neither log the ERROR again, as for a request Dispatch never read. A
// hold of an earlier request of the head, below the wait's own, counts for nothing.
//
// Dispatch holds at each whole minute from the first to the nineteenth, through a writer that
// stamps on the store's fake, and the loop passes every 30 seconds of it for 40 minutes.
func TestARequestDispatchHoldsLogsNoErrorUntilItStopsHolding(t *testing.T) {
	const minute = time.Minute
	for _, tc := range []struct {
		name string
		// below is how far below the wait's own request the revision Dispatch holds is.
		below        uint64
		wantErrorsAt []time.Duration
		wantHeld     int
	}{
		{name: "Dispatch holds the wait's request", wantErrorsAt: []time.Duration{30 * minute, 40 * minute}, wantHeld: 10},
		{name: "Dispatch holds an earlier request only", below: 1, wantErrorsAt: []time.Duration{10 * minute, 20 * minute, 30 * minute, 40 * minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			readyHead(t, s)
			z, pub := testSummarizer(s, 0), &recPub{}
			logs := &logtest.Buffer{}
			logger := logging.NewWithWriter("test", logs)

			start := fake.Now()
			z.pass(t.Context(), pub, logger, start.UnixMilli())
			requested := asked(t, z)
			claimed, _ := recordRunsStored(t, s)
			stream := streamOf(t, writer)
			seen := heldLog{start: start}
			for fake.Now().Sub(start) < 40*minute {
				fake.Advance(30 * time.Second)
				at := fake.Now().Sub(start)
				if at%minute == 0 && at < 20*minute && !holdCached(t, writer, s, fake, requested-tc.below, stream) {
					t.Fatalf("at %v Dispatch's hold of request %d changed no record", at, requested-tc.below)
				}
				seen.pass(t, z, pub, logger, logs, fake.Now())
				if pub.count() != 0 {
					t.Fatalf("published %d settlements at %v with no answer", pub.count(), at)
				}
				if wait, ok := waiting(z); !ok || wait.generation != claimed.Claim.Generation || wait.requested != requested {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want the claim of generation %d at its request %d", at, wait, ok, claimed.Claim.Generation, requested)
				}
			}
			if !slices.Equal(seen.errorsAt, tc.wantErrorsAt) || seen.held != tc.wantHeld {
				t.Fatalf("the wait logged its ERROR at %v and %d held lines, want %v and %d:\n%s", seen.errorsAt, seen.held, tc.wantErrorsAt, tc.wantHeld, logs.String())
			}
			if st, _ := recordRunsStored(t, s); st.LastEventAt != claimed.LastEventAt || st.Hash() != claimed.Hash() || st.Generation != claimed.Generation {
				t.Fatalf("Dispatch's holds moved the record's last event, snapshot or generation: %+v, want those of %+v", st, claimed)
			}
		})
	}
}

// A listener that takes a claim over (TakeOverClaim) starts from the hold the record already
// carries (waitFor), so a hold Dispatch wrote before the takeover, and has not written again
// since, counts for nothing: listener A claims and asks, Dispatch holds A's request once, a
// minute on, and then holds it no more, and B, taking the claim over past A's window, logs its
// first ERROR at its fifth unanswered look, 10 minutes after the takeover, as for a request
// Dispatch never held. B passes every 30 seconds of the fake for 12 minutes.
func TestATakeoverCountsNoHoldWrittenBeforeIt(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	a, b := openVerifyingStore(t, conn, fake), openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	readyHead(t, a, b)
	za, zb, pub := testSummarizer(a, 0), testSummarizer(b, 0), &recPub{}

	za.pass(t.Context(), pub, logging.New("a"), fake.Now().UnixMilli())
	requested := asked(t, za)
	fake.Advance(time.Minute)
	if marked, err := writer.MarkHeld(context.Background(), verifyHead, requested, streamOf(t, writer)); err != nil || !marked {
		t.Fatalf("Dispatch's hold of A's request %d: marked %v, %v", requested, marked, err)
	}
	stamped := fake.Now().UnixMilli()
	waitHeadCached(t, func(st State) bool { return st.VerifyHeldAt == stamped && st.Claim != nil }, b)

	claimed, _ := recordRunsStored(t, a)
	takeover := time.UnixMilli(claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute)
	fake.Set(takeover)
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("b", logs)
	zb.pass(t.Context(), pub, logger, takeover.UnixMilli())
	if got := asked(t, zb); got != requested {
		t.Fatalf("B waits at request %d, want A's request %d", got, requested)
	}
	seen := heldLog{start: takeover}
	for fake.Now().Sub(takeover) < 12*time.Minute {
		fake.Advance(30 * time.Second)
		seen.pass(t, zb, pub, logger, logs, fake.Now())
	}
	if pub.count() != 0 || seen.held != 0 || !slices.Equal(seen.errorsAt, []time.Duration{10 * time.Minute}) {
		t.Fatalf("after the takeover B published %d, logged %d held lines and its ERROR at %v; want none, none and 10m0s:\n%s",
			pub.count(), seen.held, seen.errorsAt, logs.String())
	}
}

// Dispatch's hold (Writer.MarkHeld) writes only a record the bucket holds, never moves the hold of
// a newer request back to an earlier one, and is refused when read in a stream the bucket is no
// longer held in.
func TestAHoldWritesOnlyANewerHoldOnARecordTheBucketHolds(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	stream := streamOf(t, writer)
	ctx := context.Background()

	if marked, err := writer.MarkHeld(ctx, verifyHead, 5, stream); err != nil || marked {
		t.Fatalf("a hold of a head the bucket holds no record of: marked %v, %v; want nothing written", marked, err)
	}
	if _, err := s.kv().Get(verifyRecordKey); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("a hold of a head with no record made one: %v", err)
	}

	readyHead(t, s)
	held := fake.Now().UnixMilli()
	if marked, err := writer.MarkHeld(ctx, verifyHead, 5, stream); err != nil || !marked {
		t.Fatalf("a hold of request 5: marked %v, %v", marked, err)
	}
	fake.Advance(time.Minute)
	if marked, err := writer.MarkHeld(ctx, verifyHead, 4, stream); err != nil || marked {
		t.Fatalf("a hold of the earlier request 4 a minute later: marked %v, %v; want nothing written", marked, err)
	}
	if _, err := writer.MarkHeld(ctx, verifyHead, 6, stream+1); !IsStreamChanged(err) {
		t.Fatalf("a hold read in another stream answered %v, want the stream's refusal", err)
	}
	if st, _ := recordRunsStored(t, s); st.VerifyHeldRev != 5 || st.VerifyHeldAt != held {
		t.Fatalf("the record holds the hold of request %d at %d, want request 5 at %d", st.VerifyHeldRev, st.VerifyHeldAt, held)
	}
}

// A hold read in a bucket since deleted and created again blocks no later hold of the head. The
// bucket is created again between MarkHeld's stream check and its write, the race
// TestAStampReadInABucketSinceCreatedAgainAuthorizesNothing makes for MarkVerified, so the old
// bucket's revision lands on the new record. The listener then claims and asks at a smaller
// revision of the new bucket, and Dispatch holds that request every minute for 30 minutes, as for a
// suite GitHub keeps running: a hold of another stream is replaced whatever its revision, so each
// lands, and the listener logs held lines and no ERROR. In the control row the bucket is created
// again before the stream check, which refuses the old hold.
func TestAHoldReadInABucketSinceCreatedAgainBlocksNoLaterHold(t *testing.T) {
	for _, tc := range []struct {
		name string
		race bool
	}{
		{name: "the bucket is created again before the hold's stream check"},
		{name: "the bucket is created again between the hold's stream check and its write", race: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBucketRig(t)
			ctx, s, writer, z, pub, logs, logger, fake, stale := context.Background(), r.s, r.writer, r.z, r.pub, r.logs, r.logger, r.fake, r.stale
			if tc.race {
				r.holdAcrossRecreate(t, func() { recreateCIBucket(t, r.conn, s) })
			} else {
				recreateCIBucket(t, r.conn, s)
				if _, err := writer.MarkHeld(ctx, verifyHead, stale.Revision, stale.Stream); !IsStreamChanged(err) {
					t.Fatalf("a hold read in the old bucket after the recreate answered %v, want the stream's refusal", err)
				}
			}
			before, _ := recordRunsStored(t, s)
			waitHeadCached(t, func(st State) bool { return st.VerifyHeldRev == before.VerifyHeldRev && st.Claim == nil }, s)

			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			fresh := asked(t, z)
			if stale.Revision <= fresh {
				t.Fatalf("the old bucket's request is at %d, not past the new bucket's at %d: the row needs it past", stale.Revision, fresh)
			}
			current := streamOf(t, writer)
			start := fake.Now()
			seen := heldLog{start: start}
			landed := 0
			for fake.Now().Sub(start) < 30*time.Minute {
				fake.Advance(30 * time.Second)
				at := fake.Now().Sub(start)
				if at%time.Minute == 0 && holdCached(t, writer, s, fake, fresh, current) {
					landed++
				}
				seen.pass(t, z, pub, logger, logs, fake.Now())
				if wait, ok := waiting(z); !ok || wait.requested != fresh {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want its request %d", at, wait, ok, fresh)
				}
			}
			if landed != 30 || seen.held == 0 || len(seen.errorsAt) != 0 {
				t.Fatalf("Dispatch held request %d every minute for 30 minutes, over a record whose hold was request %d: %d of 30 holds landed, the listener logged %d held lines and its ERROR at %v; want 30, some and none",
					fresh, before.VerifyHeldRev, landed, seen.held, seen.errorsAt)
			}
		})
	}
}

// recreateCIBucket deletes the CI bucket and creates it again, rewatches s on it, and writes
// recordRunsHead's ready record into the new bucket, which carries no claim.
func recreateCIBucket(t *testing.T, conn *natsgo.Conn, s *Store) {
	t.Helper()
	if err := s.watcher.KV().Streams().DeleteKeyValue(testnats.Context(t), bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
	if err := s.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("rewatch: %v", err)
	}
	readyHead(t, s)
	waitHeadCached(t, func(st State) bool { return st.Claim == nil }, s)
}

// bucketRig is a verifying listener store whose summary loop has claimed recordRunsHead and asked
// about it in a bucket the row will create again, and a Dispatch writer of the same bucket, both
// stamping on fake. Another head's 40 records put the old bucket's revisions past those the new
// bucket will number, so the old bucket's request, stale, is past any request of the new one.
type bucketRig struct {
	conn   *natsgo.Conn
	fake   *clocktest.Fake
	s      *Store
	writer *Writer
	z      *summarizer
	pub    *recPub
	logs   *logtest.Buffer
	logger *logging.Logger
	stale  contracts.CIVerifyRequest
}

func newBucketRig(t *testing.T) *bucketRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	r := &bucketRig{conn: conn, fake: verifyFake(), pub: &recPub{}, logs: &logtest.Buffer{}}
	r.s = openVerifyingStore(t, conn, r.fake)
	r.writer = dispatchWriter(t, conn, WithWriterClock(stampsOn(t, r.fake)))
	for i := range 40 {
		other := recordRunsCheck("lint", uint64(i+1), "queued", "", "2026-11-22T00:05:00Z")
		other.SHA = "1111111111111111111111111111111111111111"
		if err := r.s.Record(context.Background(), other); err != nil {
			t.Fatalf("record another head: %v", err)
		}
	}
	readyHead(t, r.s)
	r.z = testSummarizer(r.s, 0)
	r.logger = logging.NewWithWriter("test", r.logs)
	r.z.pass(t.Context(), r.pub, r.logger, r.fake.Now().UnixMilli())
	requests, err := r.writer.VerifyRequests(context.Background())
	if err != nil || len(requests) != 1 {
		t.Fatalf("the old bucket's requests are %+v (%v), want the head's one", requests, err)
	}
	r.stale = requests[0]
	return r
}

// holdAcrossRecreate has Dispatch hold the old bucket's request (MarkHeld) while during, which
// creates the bucket again, runs at the hold's first compare-and-swap attempt, after its stream
// check and its read of the old record and before its write: the race
// TestAStampReadInABucketSinceCreatedAgainAuthorizesNothing makes for MarkVerified. It fails t
// unless the hold lands on the new record at its second attempt.
func (r *bucketRig) holdAcrossRecreate(t *testing.T, during func()) {
	t.Helper()
	attempts := 0
	r.writer.store.casHook = func(string) {
		attempts++
		if attempts == 1 {
			during()
		}
	}
	changed, err := r.writer.MarkHeld(context.Background(), verifyHead, r.stale.Revision, r.stale.Stream)
	r.writer.store.casHook = nil
	if err != nil || !changed || attempts != 2 {
		t.Fatalf("the in-flight hold of the old bucket's request %d: changed %v, %v, in %d attempts; want it landed on the new record at its second attempt", r.stale.Revision, changed, err, attempts)
	}
}

// A hold the listener's wait can count is one of the stream its request is of: a hold of an
// earlier bucket's request that lands after the wait began, because the bucket was created again
// between that hold's stream check and its write, counts for nothing, and the wait's first ERROR
// comes at its fifth unanswered look, 10 minutes after it asked. The listener asks in the old
// bucket, Dispatch reads that request and holds it, and the bucket is created again under the
// hold's first write, where the listener claims the head again and asks in the new bucket before
// the hold's retry lands on the new record. In the control row the bucket is created again first,
// and Dispatch holds the new request once, a minute after it was asked: that hold counts, so the
// first ERROR comes one look later, 12 minutes after the ask. Dispatch holds nothing more, and the
// listener passes every 30 seconds of the fake for 12 minutes after the ask.
func TestAHoldOfAnEarlierBucketDoesNotDelayANewWaitsError(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stale        bool
		wantHeld     int
		wantErrorsAt []time.Duration
	}{
		{name: "Dispatch holds the new request once", wantHeld: 1, wantErrorsAt: []time.Duration{12 * time.Minute}},
		{name: "a hold of the old bucket's request lands after the new wait began", stale: true, wantErrorsAt: []time.Duration{10 * time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBucketRig(t)
			s, writer, z, pub, logs, logger, fake, stale := r.s, r.writer, r.z, r.pub, r.logs, r.logger, r.fake, r.stale
			// askAgain creates the bucket again and has the listener claim and ask in it.
			askAgain := func() {
				recreateCIBucket(t, r.conn, s)
				z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			}
			if tc.stale {
				r.holdAcrossRecreate(t, askAgain)
				waitHeadCached(t, func(st State) bool { return st.VerifyHeldRev == stale.Revision }, s)
			} else {
				askAgain()
			}
			start := fake.Now()
			fresh := asked(t, z)
			if wait, _ := waiting(z); fresh >= stale.Revision || wait.heldAt != 0 {
				t.Fatalf("the new wait asks at %d with the hold %d counted, want below the old bucket's request %d, with no hold counted", fresh, wait.heldAt, stale.Revision)
			}
			if !tc.stale {
				fake.Advance(time.Minute)
				if !holdCached(t, writer, s, fake, fresh, streamOf(t, writer)) {
					t.Fatalf("Dispatch's hold of the new request %d changed no record", fresh)
				}
			}
			seen := heldLog{start: start}
			for fake.Now().Sub(start) < 12*time.Minute {
				fake.Advance(30 * time.Second)
				seen.pass(t, z, pub, logger, logs, fake.Now())
				if wait, ok := waiting(z); !ok || wait.requested != fresh {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want its request %d", fake.Now().Sub(start), wait, ok, fresh)
				}
			}
			if pub.count() != 0 || seen.held != tc.wantHeld || !slices.Equal(seen.errorsAt, tc.wantErrorsAt) {
				t.Fatalf("after the ask the listener published %d, logged %d held lines and its ERROR at %v; want none, %d and %v:\n%s",
					pub.count(), seen.held, seen.errorsAt, tc.wantHeld, tc.wantErrorsAt, logs.String())
			}
		})
	}
}

// A stream the listener cannot read leaves the head alerting. The listener store's stream reads go
// through a jetstream handle whose API prefix nothing answers, so each fails at once; its other
// reads and writes, and its cache, work. With Dispatch down, a wait whose stream ask could not read
// still has its request, counts no hold, and logs its ERROR 10, 20 and 30 minutes after it asked,
// as a wait whose stream ask read does. With Dispatch holding every minute it does the same: a wait
// with no stream counts no hold, whatever stream the hold is of. Where only ask's stream read
// fails, the wait reads the stream again at its next look, so Dispatch's holds, one a minute, count
// from then on and no ERROR comes. The listener passes every 30 seconds of the fake for 30 minutes
// after it asked.
//
// Ask's stream read whose reply the drop of its connection lost (waitStream) is logged at WARN, and
// the request is written once the connection is back, with no stream: the rig's hold withholds the
// read's reply and cuts the connection, and the pass logging the loss waits for the client to
// reconnect, as after an outage shorter than the pass. Dispatch then holds the request, and the
// look at the wait's timeout reads the stream again and counts the hold. Its control is a look
// that does not read again a stream ask could not read (verify.go), under which that look counts
// no hold.
func TestAStreamTheListenerCannotReadLeavesTheHeadAlerting(t *testing.T) {
	const minute = time.Minute
	for _, tc := range []struct {
		name string
		// fails is how many of the store's stream reads fail: none, all, or ask's alone.
		fails string
		// holds is whether Dispatch holds the wait's request every minute; wantHeld is whether
		// the listener counts any of those holds.
		holds, wantHeld bool
		wantErrorsAt    []time.Duration
	}{
		{name: "the stream reads, Dispatch down", fails: "none", wantErrorsAt: []time.Duration{10 * minute, 20 * minute, 30 * minute}},
		{name: "every stream read fails, Dispatch down", fails: "all", wantErrorsAt: []time.Duration{10 * minute, 20 * minute, 30 * minute}},
		{name: "every stream read fails, Dispatch holds every minute", fails: "all", holds: true, wantErrorsAt: []time.Duration{10 * minute, 20 * minute, 30 * minute}},
		{name: "ask's stream read fails, Dispatch holds every minute", fails: "ask", holds: true, wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			var broken atomic.Bool
			if tc.fails != "none" {
				nobody, err := jetstream.NewWithAPIPrefix(conn, "$NOBODY.API")
				if err != nil {
					t.Fatalf("a jetstream handle nothing answers: %v", err)
				}
				working := s.kv
				s.kv = func() bus.KeyValue {
					h := working()
					if !broken.Load() {
						return h
					}
					return bus.NewKeyValue(h.Legacy(), h.WatchHandle(), nobody)
				}
				broken.Store(true)
				if _, err := streamIdentity(t.Context(), s.kv()); err == nil {
					t.Fatal("the broken store's stream read answered no error")
				}
			}
			readyHead(t, s)
			z, pub := testSummarizer(s, 0), &recPub{}
			logs := &logtest.Buffer{}
			logger := logging.NewWithWriter("test", logs)
			start := fake.Now()
			z.pass(t.Context(), pub, logger, start.UnixMilli())
			if tc.fails == "ask" {
				broken.Store(false)
			}
			stream := streamOf(t, writer)
			seen := heldLog{start: start}
			for fake.Now().Sub(start) < 30*minute {
				fake.Advance(30 * time.Second)
				if wait, _ := waiting(z); tc.holds && wait.requested != 0 && fake.Now().Sub(start)%minute == 0 && !holdCached(t, writer, s, fake, wait.requested, stream) {
					t.Fatalf("Dispatch's hold of request %d changed no record", wait.requested)
				}
				seen.pass(t, z, pub, logger, logs, fake.Now())
			}
			if pub.count() != 0 || !slices.Equal(seen.errorsAt, tc.wantErrorsAt) || (seen.held > 0) != tc.wantHeld {
				t.Fatalf("in 30 minutes the listener published %d, logged %d held lines and its ERROR at %v; want none, held lines %v and ERROR at %v:\n%s",
					pub.count(), seen.held, seen.errorsAt, tc.wantHeld, tc.wantErrorsAt, logs.String())
			}
		})
	}
	t.Run("ask's stream read lost with its connection, Dispatch holding the request", func(t *testing.T) {
		r := newRecoveryRig(t, true)
		h := head{"example-org", "example-repo", "51", "5151515151515151515151515151515151515151"}
		r.ready(t, h)
		r.fake.Advance(recoveryDebounce)
		lost := &pausingLog{Writer: r.logs, at: "checks verify stream not read", paused: make(chan struct{}), resume: make(chan struct{})}
		held := r.hold.Hold(ciStreamRead)
		asked := make(chan struct{})
		go func() {
			defer close(asked)
			r.z.pass(context.Background(), r.pub, logging.NewWithWriter("test", lost), r.fake.Now().UnixMilli())
		}()
		testwait.Receive(t, "the hold to withhold the reply of ask's stream read", held.Withheld())
		r.hold.Cut()
		testwait.Receive(t, "ask's WARN for the stream read the drop lost", lost.paused)
		if r.conn.IsConnected() {
			t.Fatal("the connection was back before ask answered the lost stream read")
		}
		r.requireWarnedLoss(t, "checks verify stream not read")
		r.hold.Restore()
		testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
			return r.conn.Status().String(), r.conn.IsConnected()
		})
		testwait.Receive(t, "the reconnect hook's Rewatch of the store", r.rewatched)
		close(lost.resume)
		testwait.Receive(t, "the end of the pass whose stream read the drop lost", asked)
		wait, waiting := r.z.waitOf(h.key())
		if !waiting || wait.requested == 0 || wait.stream != 0 {
			t.Fatalf("the pass whose stream read the drop lost holds the wait %+v (%v), want its request written with no stream", wait, waiting)
		}

		direct, closeDirect := connectNATS(t)
		t.Cleanup(closeDirect)
		writer := dispatchWriter(t, direct, WithWriterClock(stampsOn(t, r.fake)))
		stream := streamOf(t, writer)
		ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
		if marked, err := writer.MarkHeld(context.Background(), ciHead, wait.requested, stream); err != nil || !marked {
			t.Fatalf("Dispatch's hold of request %d: marked %v, %v", wait.requested, marked, err)
		}
		waitCached(t, r.store, h.key(), func(st State) bool { return st.VerifyHeldRev >= wait.requested })
		r.fake.Set(time.UnixMilli(wait.askedAt).Add(verifyTimeout))
		r.pass(r.pub)
		looked, _ := r.z.waitOf(h.key())
		if lines := warnings(r.logs, verifyHeld); len(lines) != 1 || looked.stream != stream {
			t.Fatalf("the look at the wait's timeout logged %d held lines and left the wait on stream %d, want one held line and the stream %d read again:\n%s",
				len(lines), looked.stream, stream, r.logs)
		}
	})
}

// pausingLog writes each log line to its Writer, and holds the pass that writes the first line
// naming at, once it has closed paused, until resume is closed: so the pass goes on past a loss it
// logged only once the row has its connection back, as after an outage shorter than the pass.
type pausingLog struct {
	io.Writer
	at             string
	paused, resume chan struct{}
	once           sync.Once
}

func (l *pausingLog) Write(p []byte) (int, error) {
	n, err := l.Writer.Write(p)
	if bytes.Contains(p, []byte(l.at)) {
		l.once.Do(func() {
			close(l.paused)
			<-l.resume
		})
	}
	return n, err
}
