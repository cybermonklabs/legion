package cistore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// verifyHeld is the summary loop's INFO line at a verifyTimeout of a request Dispatch held its
// answer to since the loop's last look (Writer.MarkHeld), in place of the WARN of a request
// unanswered.
const verifyHeld = "checks verify request held; Dispatch read that GitHub still runs a check suite of the head"

// heldPass runs one summary pass of z at now and counts the lines it logged: the ten-minute ERROR
// of a request still unanswered (verifyStillUnanswered) and the line of a request Dispatch held
// (verifyHeld). It fails t where either line is not at its level, ERROR and INFO.
func heldPass(t *testing.T, z *summarizer, pub *recPub, logger *logging.Logger, logs *logtest.Buffer, now time.Time) (errs, held int) {
	t.Helper()
	logged := len(logtest.JSONLines(t, logs.String()))
	z.pass(t.Context(), pub, logger, now.UnixMilli())
	for _, line := range logtest.JSONLines(t, logs.String())[logged:] {
		switch line["msg"] {
		case verifyStillUnanswered:
			if line["level"] != "ERROR" {
				t.Fatalf("at %v the still-unanswered request logged at %v, want ERROR: %+v", now, line["level"], line)
			}
			errs++
		case verifyHeld:
			if line["level"] != "INFO" {
				t.Fatalf("at %v the held request logged at %v, want INFO: %+v", now, line["level"], line)
			}
			held++
		}
	}
	return errs, held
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
			var errorsAt []time.Duration
			held := 0
			for fake.Now().Sub(start) < 40*minute {
				fake.Advance(30 * time.Second)
				at := fake.Now().Sub(start)
				if at%minute == 0 && at < 20*minute {
					if changed, err := writer.MarkHeld(context.Background(), verifyHead, requested-tc.below, stream); err != nil || !changed {
						t.Fatalf("at %v Dispatch's hold of request %d: changed %v, %v", at, requested-tc.below, changed, err)
					}
					stamped := fake.Now().UnixMilli()
					waitHeadCached(t, func(st State) bool { return st.VerifyHeldAt == stamped }, s)
				}
				errs, h := heldPass(t, z, pub, logger, logs, fake.Now())
				if pub.count() != 0 {
					t.Fatalf("published %d settlements at %v with no answer", pub.count(), at)
				}
				if wait, ok := waiting(z); !ok || wait.generation != claimed.Claim.Generation || wait.requested != requested {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want the claim of generation %d at its request %d", at, wait, ok, claimed.Claim.Generation, requested)
				}
				for range errs {
					errorsAt = append(errorsAt, at)
				}
				held += h
			}
			if !slices.Equal(errorsAt, tc.wantErrorsAt) || held != tc.wantHeld {
				t.Fatalf("the wait logged its ERROR at %v and %d held lines, want %v and %d:\n%s", errorsAt, held, tc.wantErrorsAt, tc.wantHeld, logs.String())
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
	var errorsAt []time.Duration
	held := 0
	for fake.Now().Sub(takeover) < 12*time.Minute {
		fake.Advance(30 * time.Second)
		errs, h := heldPass(t, zb, pub, logger, logs, fake.Now())
		for range errs {
			errorsAt = append(errorsAt, fake.Now().Sub(takeover))
		}
		held += h
	}
	if pub.count() != 0 || held != 0 || !slices.Equal(errorsAt, []time.Duration{10 * time.Minute}) {
		t.Fatalf("after the takeover B published %d, logged %d held lines and its ERROR at %v; want none, none and 10m0s:\n%s",
			pub.count(), held, errorsAt, logs.String())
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
			conn, cleanup := connectNATS(t)
			defer cleanup()
			ctx := context.Background()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			// Another head's records put the old bucket's revisions past the new bucket's.
			for i := range 40 {
				other := recordRunsCheck("lint", uint64(i+1), "queued", "", "2026-11-22T00:05:00Z")
				other.SHA = "1111111111111111111111111111111111111111"
				if err := s.Record(ctx, other); err != nil {
					t.Fatalf("record another head: %v", err)
				}
			}
			readyHead(t, s)
			z, pub := testSummarizer(s, 0), &recPub{}
			logs := &logtest.Buffer{}
			logger := logging.NewWithWriter("test", logs)
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			requests, err := writer.VerifyRequests(ctx)
			if err != nil || len(requests) != 1 {
				t.Fatalf("the old bucket's requests are %+v (%v), want the head's one", requests, err)
			}
			stale := requests[0]

			recreate := func() { recreateCIBucket(t, conn, s) }
			if tc.race {
				attempts := 0
				writer.store.casHook = func(string) {
					attempts++
					if attempts == 1 {
						recreate()
					}
				}
				changed, err := writer.MarkHeld(ctx, verifyHead, stale.Revision, stale.Stream)
				writer.store.casHook = nil
				if err != nil || !changed || attempts != 2 {
					t.Fatalf("the in-flight hold of the old bucket's request %d: changed %v, %v, in %d attempts; want it landed on the new record at its second attempt", stale.Revision, changed, err, attempts)
				}
			} else {
				recreate()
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
			var errorsAt []time.Duration
			held, landed := 0, 0
			for fake.Now().Sub(start) < 30*time.Minute {
				fake.Advance(30 * time.Second)
				at := fake.Now().Sub(start)
				if at%time.Minute == 0 {
					changed, err := writer.MarkHeld(ctx, verifyHead, fresh, current)
					if err != nil {
						t.Fatalf("at %v Dispatch's hold of request %d: %v", at, fresh, err)
					}
					if changed {
						landed++
						stamped := fake.Now().UnixMilli()
						waitHeadCached(t, func(st State) bool { return st.VerifyHeldAt == stamped }, s)
					}
				}
				errs, h := heldPass(t, z, pub, logger, logs, fake.Now())
				for range errs {
					errorsAt = append(errorsAt, at)
				}
				held += h
				if wait, ok := waiting(z); !ok || wait.requested != fresh {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want its request %d", at, wait, ok, fresh)
				}
			}
			if landed != 30 || held == 0 || len(errorsAt) != 0 {
				t.Fatalf("Dispatch held request %d every minute for 30 minutes, over a record whose hold was request %d: %d of 30 holds landed, the listener logged %d held lines and its ERROR at %v; want 30, some and none",
					fresh, before.VerifyHeldRev, landed, held, errorsAt)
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
			conn, cleanup := connectNATS(t)
			defer cleanup()
			ctx := context.Background()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			// Another head's records put the old bucket's revisions past the new bucket's.
			for i := range 40 {
				other := recordRunsCheck("lint", uint64(i+1), "queued", "", "2026-11-22T00:05:00Z")
				other.SHA = "1111111111111111111111111111111111111111"
				if err := s.Record(ctx, other); err != nil {
					t.Fatalf("record another head: %v", err)
				}
			}
			readyHead(t, s)
			z, pub := testSummarizer(s, 0), &recPub{}
			logs := &logtest.Buffer{}
			logger := logging.NewWithWriter("test", logs)
			z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			requests, err := writer.VerifyRequests(ctx)
			if err != nil || len(requests) != 1 {
				t.Fatalf("the old bucket's requests are %+v (%v), want the head's one", requests, err)
			}
			stale := requests[0]

			// askAgain creates the bucket again and has the listener claim and ask in it.
			askAgain := func() {
				recreateCIBucket(t, conn, s)
				z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
			}
			if tc.stale {
				attempts := 0
				writer.store.casHook = func(string) {
					attempts++
					if attempts == 1 {
						askAgain()
					}
				}
				changed, err := writer.MarkHeld(ctx, verifyHead, stale.Revision, stale.Stream)
				writer.store.casHook = nil
				if err != nil || !changed || attempts != 2 {
					t.Fatalf("the in-flight hold of the old bucket's request %d: changed %v, %v, in %d attempts; want it landed on the new record at its second attempt", stale.Revision, changed, err, attempts)
				}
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
				if changed, err := writer.MarkHeld(ctx, verifyHead, fresh, streamOf(t, writer)); err != nil || !changed {
					t.Fatalf("Dispatch's hold of the new request %d: changed %v, %v", fresh, changed, err)
				}
				stamped := fake.Now().UnixMilli()
				waitHeadCached(t, func(st State) bool { return st.VerifyHeldAt == stamped }, s)
			}
			var errorsAt []time.Duration
			held := 0
			for fake.Now().Sub(start) < 12*time.Minute {
				fake.Advance(30 * time.Second)
				errs, h := heldPass(t, z, pub, logger, logs, fake.Now())
				for range errs {
					errorsAt = append(errorsAt, fake.Now().Sub(start))
				}
				held += h
				if wait, ok := waiting(z); !ok || wait.requested != fresh {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want its request %d", fake.Now().Sub(start), wait, ok, fresh)
				}
			}
			if pub.count() != 0 || held != tc.wantHeld || !slices.Equal(errorsAt, tc.wantErrorsAt) {
				t.Fatalf("after the ask the listener published %d, logged %d held lines and its ERROR at %v; want none, %d and %v:\n%s",
					pub.count(), held, errorsAt, tc.wantHeld, tc.wantErrorsAt, logs.String())
			}
		})
	}
}
