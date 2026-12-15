package cistore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// verifyHeld is the summary loop's INFO line at a verifyTimeout of a request Dispatch held its
// answer to since the loop's last look (Writer.MarkHeld), in place of the WARN of a request
// unanswered.
const verifyHeld = "checks verify request held; Dispatch read that GitHub still runs a check suite of the head"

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
				logged := len(logtest.JSONLines(t, logs.String()))
				z.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
				if pub.count() != 0 {
					t.Fatalf("published %d settlements at %v with no answer", pub.count(), at)
				}
				if wait, ok := waiting(z); !ok || wait.generation != claimed.Claim.Generation || wait.requested != requested {
					t.Fatalf("at %v the loop holds wait %+v (held %v), want the claim of generation %d at its request %d", at, wait, ok, claimed.Claim.Generation, requested)
				}
				for _, line := range logtest.JSONLines(t, logs.String())[logged:] {
					switch line["msg"] {
					case verifyStillUnanswered:
						if line["level"] != "ERROR" {
							t.Fatalf("at %v the still-unanswered request logged at %v, want ERROR: %+v", at, line["level"], line)
						}
						errorsAt = append(errorsAt, at)
					case verifyHeld:
						if line["level"] != "INFO" {
							t.Fatalf("at %v the held request logged at %v, want INFO: %+v", at, line["level"], line)
						}
						held++
					}
				}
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
		logged := len(logtest.JSONLines(t, logs.String()))
		zb.pass(t.Context(), pub, logger, fake.Now().UnixMilli())
		for _, line := range logtest.JSONLines(t, logs.String())[logged:] {
			switch line["msg"] {
			case verifyStillUnanswered:
				errorsAt = append(errorsAt, fake.Now().Sub(takeover))
			case verifyHeld:
				held++
			}
		}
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
