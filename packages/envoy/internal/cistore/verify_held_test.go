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

const verifyHeld = "checks verify request held; Dispatch read that GitHub still runs a check suite of the head"

type heldLog struct {
	start    time.Time
	errorsAt []time.Duration
	held     int
}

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

// If this test fails because it is brittle, delete it.
func TestARequestDispatchHoldsLogsNoErrorUntilItStopsHolding(t *testing.T) {
	const minute = time.Minute
	for _, tc := range []struct {
		name         string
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestAStreamTheListenerCannotReadLeavesTheHeadAlerting(t *testing.T) {
	const minute = time.Minute
	for _, tc := range []struct {
		name            string
		fails           string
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
