//go:build testhooks

package cistore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestVerifyPlacesReadsEachRequestsHoldFromItsRecordWhicheverProcessWroteIt(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	holder := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	other := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	third := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	stream := streamOf(t, holder)
	ctx := context.Background()
	request := contracts.CIVerifyRequest{Head: verifyHead, Revision: 5, Stream: stream}
	noRecord := contracts.CIVerifyRequest{Head: contracts.CIHead{Owner: "verify", Repo: "requests", Number: "2", SHA: "0123456789abcdef0123456789abcdef01234567"}, Revision: 7, Stream: stream}
	holds := func(writer *Writer, requests ...contracts.CIVerifyRequest) []time.Time {
		t.Helper()
		places, err := writer.VerifyPlaces(ctx, requests)
		if err != nil {
			t.Fatalf("VerifyPlaces: %v", err)
		}
		held := make([]time.Time, len(places))
		for i, place := range places {
			held[i] = place.Held
		}
		return held
	}

	readyHead(t, s)
	if got := holds(third, request, noRecord); !got[0].IsZero() || !got[1].IsZero() {
		t.Fatalf("before any hold the records answered %v, want no hold of either request", got)
	}
	held := time.UnixMilli(fake.Now().UnixMilli())
	if marked, err := holder.MarkHeld(ctx, verifyHead, request.Revision, stream); err != nil || !marked {
		t.Fatalf("a hold of request %d: marked %v, %v", request.Revision, marked, err)
	}
	if got := holds(other, request, noRecord); !got[0].Equal(held) || !got[1].IsZero() {
		t.Fatalf("the other process read the holds %v, want request %d held at %v, as the record holds it, and none of a head with no record", got, request.Revision, held)
	}
	for _, unheld := range []contracts.CIVerifyRequest{
		{Head: verifyHead, Revision: request.Revision + 1, Stream: stream},
		{Head: verifyHead, Revision: request.Revision, Stream: stream + 1},
	} {
		if got := holds(third, unheld); !got[0].IsZero() {
			t.Fatalf("a request at revision %d of stream %d, which the record's hold is not of, read held at %v", unheld.Revision, unheld.Stream, got[0])
		}
	}

	fake.Advance(30 * time.Second)
	again := time.UnixMilli(fake.Now().UnixMilli())
	if marked, err := holder.MarkHeld(ctx, verifyHead, request.Revision, stream); err != nil || !marked {
		t.Fatalf("a second hold of request %d: marked %v, %v", request.Revision, marked, err)
	}
	if got := holds(holder, request); !got[0].Equal(again) {
		t.Fatalf("the process that held request %d again read its hold at %v, want %v", request.Revision, got[0], again)
	}
}

func TestVerifyPlacesRefreshesAnAbsentHoldAnotherProcessWroteBeforeFreshnessExpires(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	readyHead(t, s)
	reader := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	holder := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	request := contracts.CIVerifyRequest{Head: verifyHead, Revision: 5, Stream: streamOf(t, reader)}
	requests := []contracts.CIVerifyRequest{request}
	if places, err := reader.VerifyPlaces(t.Context(), requests); err != nil || len(places) != 1 || !places[0].Held.IsZero() {
		t.Fatalf("before any held answer the record is placed as %+v, %v; want no hold", places, err)
	}
	fake.Advance(time.Second)
	held := time.UnixMilli(fake.Now().UnixMilli())
	if marked, err := holder.MarkHeld(t.Context(), request.Head, request.Revision, request.Stream); err != nil || !marked {
		t.Fatalf("the other process's held answer: marked %v, %v", marked, err)
	}

	places, err := reader.VerifyPlaces(t.Context(), requests)

	if err != nil || len(places) != 1 || !places[0].Held.Equal(held) {
		t.Fatalf("after the other process held the answer, placement = %+v, %v; want the record's hold at %s despite the one-second-old cached absence", places, err, held)
	}
}

type laggingPlacementGets struct {
	jetstream.KeyValue
	key   string
	entry jetstream.KeyValueEntry
}

func (g laggingPlacementGets) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if key != g.key {
		return g.KeyValue.Get(ctx, key)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g.entry == nil {
		return nil, jetstream.ErrKeyNotFound
	}
	return g.entry, nil
}

func TestVerifyPlacesUsesTheLatestHeldTimestampWhenDirectReadsLag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		absent bool
	}{
		{name: "an earlier held record"},
		{name: "an absent record", absent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			readyHead(t, s)
			holder := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			revision, err := s.requestVerify(t.Context(), verifyHead, 1, "")
			if err != nil {
				t.Fatalf("write the verify request: %v", err)
			}
			request := listedRequest(t, holder, revision)
			if listed, written, ok, err := holder.VerifyRequest(verifyHead); err != nil || !ok || listed != request {
				t.Fatalf("the holder's request = %+v, %t, %v; want %+v", listed, ok, err, request)
			} else {
				fake.Set(written.Truncate(time.Millisecond).Add(time.Minute))
			}
			earlier := fake.Now()
			if marked, err := holder.MarkHeld(t.Context(), request.Head, request.Revision, request.Stream); err != nil || !marked {
				t.Fatalf("write the earlier hold: marked %t, %v", marked, err)
			}
			stale, err := s.kv().WatchHandle().Get(testnats.Context(t), verifyRecordKey)
			if err != nil {
				t.Fatalf("read the earlier held record: %v", err)
			}
			fake.Advance(time.Minute)
			held := fake.Now()
			if marked, err := holder.MarkHeld(t.Context(), request.Head, request.Revision, request.Stream); err != nil || !marked {
				t.Fatalf("write the later hold: marked %t, %v", marked, err)
			}
			if stored, _ := recordRunsStored(t, s); stored.VerifyHeldAt != held.UnixMilli() || stored.VerifyHeldRev != request.Revision || stored.VerifyHeldStream != request.Stream {
				t.Fatalf("the bucket holds %+v; want request %+v held at %s", stored, request, held)
			}
			if tc.absent {
				stale = nil
			}
			reader := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)), WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
				direct := laggingPlacementGets{KeyValue: kv.WatchHandle(), key: verifyRecordKey, entry: stale}
				return bus.NewKeyValue(kv.Legacy(), direct, kv.Streams())
			}))
			current := listedRequest(t, reader, revision)

			places, err := reader.VerifyPlaces(t.Context(), []contracts.CIVerifyRequest{current})

			if err != nil || len(places) != 1 {
				t.Fatalf("placement with a lagging direct read = %+v, %v; want one current place", places, err)
			}
			if place := places[0]; place.Request != request || !place.Held.Equal(held) || !place.At().Equal(held) {
				t.Fatalf("placement with %s = %+v, at %s; want request %+v at its later hold %s, not the earlier hold %s or its write", tc.name, place, place.At(), request, held, earlier)
			}
		})
	}
}

type pacedGets struct {
	natsgo.KeyValue
	leader    bus.KeyValue
	clock     *clocktest.Fake
	each      time.Duration
	failing   string
	failEvery int64
	gets      atomic.Int64
}

func (g *pacedGets) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	read := g.gets.Add(1)
	if key == g.failing || g.failEvery > 0 && read%g.failEvery == 0 {
		return nil, errors.New("the bucket did not answer the get")
	}
	g.clock.Advance(g.each)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return g.leader.NewestFromLeader(ctx, key)
}

func pacedReader(t *testing.T, conn *natsgo.Conn, fake *clocktest.Fake, each time.Duration) (*Writer, *pacedGets) {
	t.Helper()
	reader := dispatchWriter(t, conn, WithWriterClock(fake))
	kv := reader.store.kv()
	paced := &pacedGets{KeyValue: kv.Legacy(), leader: kv, clock: fake, each: each}
	slowed := bus.NewKeyValue(paced, kv.WatchHandle(), kv.Streams())
	reader.store.kv = func() bus.KeyValue { return slowed }
	return reader, paced
}

func TestVerifyPlacesMakesProgressWhenSuccessfulReadsHaveTheSameClockValue(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	started := fake.Now()
	s := openVerifyingStore(t, conn, fake)
	readyHead(t, s)
	holder := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	stream := streamOf(t, holder)
	requests := make([]contracts.CIVerifyRequest, 0, 7)
	for i := range 6 {
		requests = append(requests, contracts.CIVerifyRequest{Head: contracts.CIHead{Owner: "verify", Repo: "requests", Number: strconv.Itoa(100 + i), SHA: fmt.Sprintf("%040x", 100+i)}, Revision: uint64(i + 1), Stream: stream})
	}
	last := contracts.CIVerifyRequest{Head: verifyHead, Revision: 7, Stream: stream}
	requests = append(requests, last)
	reader, interrupted := pacedReader(t, conn, fake, 0)
	interrupted.failEvery = 4
	for range 3 {
		places, _ := reader.VerifyPlaces(t.Context(), requests)
		if !places[len(places)-1].Held.IsZero() {
			t.Fatalf("before any held answer the last request is placed as %+v", places[len(places)-1])
		}
	}
	held := time.UnixMilli(fake.Now().UnixMilli())
	if marked, err := holder.MarkHeld(t.Context(), last.Head, last.Revision, last.Stream); err != nil || !marked {
		t.Fatalf("hold the last request: marked %v, %v", marked, err)
	}
	for pass := 1; pass <= 3; pass++ {
		before := interrupted.gets.Load()
		places, err := reader.VerifyPlaces(t.Context(), requests)
		if read := interrupted.gets.Load() - before; read > 4 {
			t.Fatalf("pass %d made %d reads after the fourth read's failure", pass, read)
		}
		if !fake.Now().Equal(started) {
			t.Fatalf("the tied-clock fixture advanced from %s to %s", started, fake.Now())
		}
		if places[len(places)-1].Held.Equal(held) {
			return
		}
		if err == nil {
			t.Fatalf("pass %d read no newer hold and reported no failed read: %+v", pass, places)
		}
	}
	t.Fatal("three passes stopped by transient reads never refreshed the last request's hold while successful reads shared one clock value")
}

func TestVerifyPlacesReachesEveryRecordAcrossPassesWhoseReadsEachEndAtTheirBound(t *testing.T) {
	t.Parallel()
	const (
		notHeld = 600
		each    = 50 * time.Millisecond
	)
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	holder := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	stream := streamOf(t, holder)
	ctx := context.Background()
	readyHead(t, s)
	requests := make([]contracts.CIVerifyRequest, 0, notHeld+1)
	for i := range notHeld {
		requests = append(requests, contracts.CIVerifyRequest{Head: contracts.CIHead{Owner: "verify", Repo: "requests", Number: strconv.Itoa(100 + i), SHA: fmt.Sprintf("%040x", 100+i)}, Revision: uint64(i + 1), Stream: stream})
	}
	last := contracts.CIVerifyRequest{Head: verifyHead, Revision: notHeld + 1, Stream: stream}
	requests = append(requests, last)
	held := time.UnixMilli(fake.Now().UnixMilli())
	if marked, err := holder.MarkHeld(ctx, verifyHead, last.Revision, stream); err != nil || !marked {
		t.Fatalf("a hold of the last request: marked %v, %v", marked, err)
	}
	reader, paced := pacedReader(t, conn, fake, each)
	bound := int64(RecordWait/each) + 1
	passes := (len(requests) + int(bound) - 2) / int(bound-1)
	for pass := 1; ; pass++ {
		before := paced.gets.Load()
		started := fake.Now()
		places, err := reader.VerifyPlaces(ctx, requests)
		if read := paced.gets.Load() - before; read > bound || fake.Now().Sub(started) > RecordWait+each {
			t.Fatalf("pass %d read %d records in %v, past the %v every pass's reads share", pass, read, fake.Now().Sub(started), RecordWait)
		}
		if places[notHeld].Held.Equal(held) {
			t.Logf("with every get taking %v, %d passes of at most %d reads each found the hold of the last of %d requests", each, pass, bound, len(requests))
			return
		}
		if err == nil || pass > passes {
			t.Fatalf("after %d passes of at most %d reads each, the last of %d requests read held at %v (error %v); want its hold at %v, each pass reading on from the records the last one reached",
				pass, bound, len(requests), places[notHeld].Held, err, held)
		}
	}
}

func TestVerifyPlacesKeepsWhatItKnewOfRequestsAFailedReadDidNotReach(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	holder := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	stream := streamOf(t, holder)
	ctx := context.Background()
	readyHead(t, s)
	first := contracts.CIVerifyRequest{Head: contracts.CIHead{Owner: "verify", Repo: "requests", Number: "2", SHA: "0123456789abcdef0123456789abcdef01234567"}, Revision: 4, Stream: stream}
	request := contracts.CIVerifyRequest{Head: verifyHead, Revision: 5, Stream: stream}
	held := time.UnixMilli(fake.Now().UnixMilli())
	if marked, err := holder.MarkHeld(ctx, verifyHead, request.Revision, stream); err != nil || !marked {
		t.Fatalf("a hold of request %d: marked %v, %v", request.Revision, marked, err)
	}
	reader, paced := pacedReader(t, conn, fake, time.Millisecond)
	if places, err := reader.VerifyPlaces(ctx, []contracts.CIVerifyRequest{first, request}); err != nil || !places[1].Held.Equal(held) {
		t.Fatalf("the first read answered %+v, %v; want request %d held at %v", places, err, request.Revision, held)
	}
	fake.Advance(2 * time.Minute)
	paced.failing = Key(first.Head.Owner, first.Head.Repo, first.Head.Number, first.Head.SHA)
	places, err := reader.VerifyPlaces(ctx, []contracts.CIVerifyRequest{first, request})
	if err == nil {
		t.Fatal("a read whose first get failed answered no error")
	}
	if !places[1].Held.Equal(held) {
		t.Fatalf("after a get failed before it, request %d read held at %v (error %v); want the hold the process read before, at %v", request.Revision, places[1].Held, err, held)
	}
}

func TestVerifyPlacesPlacesARequestWrittenAgainAsTheRequestTheWatchHolds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openVerifyingStore(t, conn, verifyFake())
	head := writeVerifyRequest(t, s, strings.Repeat("e", 40)).head()
	writer := dispatchWriter(t, conn)
	listed, err := writer.VerifyRequests(testwait.Context(t))
	if err != nil || len(listed) != 1 {
		t.Fatalf("the listing answered %+v (error %v), want the one request", listed, err)
	}
	rewritten, err := s.requestVerify(t.Context(), head, 2, "")
	if err != nil {
		t.Fatalf("write the request again: %v", err)
	}
	var written time.Time
	newest := testwait.Until(t, "the watch's copy of the request written again", func() (contracts.CIVerifyRequest, bool) {
		request, at, held, err := writer.VerifyRequest(head)
		written = at
		return request, err == nil && held && request.Revision == rewritten
	})

	places, err := writer.VerifyPlaces(t.Context(), listed)

	if err != nil || len(places) != 1 {
		t.Fatalf("VerifyPlaces answered %+v (error %v), want one place", places, err)
	}
	if place := places[0]; place.Request != newest || !place.Written.Equal(written) || !place.Held.IsZero() {
		t.Fatalf("the request listed at revision %d, written again at %d since, is placed as %+v; want the request the watch holds, %+v, at its write, %v, and no hold",
			listed[0].Revision, rewritten, place, newest, written)
	}
}

// If this test fails because it is brittle, delete it.
func TestAHoldReadInABucketSinceCreatedAgainBlocksNoLaterHold(t *testing.T) {
	t.Parallel()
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
		if _, err := r.s.Record(context.Background(), other); err != nil {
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
	t.Parallel()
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
	t.Parallel()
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
}

const verifyDeferred = "checks verify request deferred; Dispatch waits for a GitHub rate limit to end"

// A deferral keeps the claim even once the head's last observation crosses the bucket's TTL.
// The same check stops a head kept waiting only by a running suite, and stops the deferred head
// at the first look at or after its deadline.
func TestAVerifyDeferralOutlastsTheHeadObservationTTL(t *testing.T) {
	for _, tc := range []struct {
		name      string
		deferRead bool
	}{
		{name: "rate deferral", deferRead: true},
		{name: "running suite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			readyHead(t, s)
			fake.Advance(time.Hour - time.Minute)
			run := newVerifyRun(t, s, fake)
			run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			revision, stream := asked(t, run.z), streamOf(t, writer)
			until := fake.Now().Add(2 * time.Hour)
			if tc.deferRead {
				deferCached(t, writer, s, revision, stream, until)
			} else if !holdCached(t, writer, s, fake, revision, stream) {
				t.Fatal("running-suite hold changed no record")
			}

			for i := 1; i <= int((2*time.Hour)/verifyTimeout); i++ {
				fake.Advance(verifyTimeout)
				run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
				st, _ := recordRunsStored(t, s)
				wait, waiting := waiting(run.z)
				if !tc.deferRead || !fake.Now().Before(until) {
					if waiting || st.Claim != nil || st.VerifyStopped != st.Hash() || st.VerifyStops != 1 || st.VerifyRetryAt != 0 {
						t.Fatalf("at %v the TTL-old head was not stopped for good: wait %v, state %+v", fake.Now(), waiting, st)
					}
					line, ok := logtest.LineWhere(logtest.JSONLines(t, run.logs.String()), func(line map[string]any) bool {
						return line["msg"] == verifyGaveUp && line["level"] == "ERROR"
					})
					if !ok || line["reason"] != "the head's last observation is the bucket's TTL old" {
						t.Fatalf("TTL give-up was not logged: %s", run.logs.String())
					}
					break
				}
				if !waiting || wait.requested != revision || st.Claim == nil || st.Claim.ID != wait.claimID ||
					st.Claim.ClaimedAt != fake.Now().UnixMilli() || st.VerifyStopped != "" || st.VerifyStops != 0 {
					t.Fatalf("at %v the deferred claim was not kept and refreshed: wait %+v, state %+v", fake.Now(), wait, st)
				}
				if held, err := s.requestHeld(verifyRecordKey); !held || err != nil {
					t.Fatalf("at %v the deferred request is not held: %v, %v", fake.Now(), held, err)
				}
				if _, ok := logtest.LineWhere(logtest.JSONLines(t, run.logs.String()), func(line map[string]any) bool {
					return line["level"] == "ERROR"
				}); ok {
					t.Fatalf("active deferral logged an error: %s", run.logs.String())
				}
			}
			if run.pub.count() != 0 {
				t.Fatal("published a settlement without an answer")
			}
		})
	}
}

// The first look at a deferral and the first look at an extension each log one INFO. A move of
// the hold's timestamp alone is not an extension; no looked-at deferral counts as a timeout.
// A different stream or older request leaves the ordinary unanswered alerts in place.
func TestAVerifyDeferralLogsOnlyNewDeadlinesForItsWait(t *testing.T) {
	for _, tc := range []struct {
		name      string
		below     uint64
		oldStream bool
	}{
		{name: "matching"},
		{name: "another stream", oldStream: true},
		{name: "earlier revision", below: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			readyHead(t, s)
			run := newVerifyRun(t, s, fake)
			run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			revision, stream := asked(t, run.z), streamOf(t, writer)
			if !tc.oldStream && tc.below == 0 {
				fake.Advance(verifyTimeout)
				run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
				if wait, ok := waiting(run.z); !ok || wait.timeouts != 1 {
					t.Fatalf("before deferral: %+v (%v), want one unanswered timeout", wait, ok)
				}
			}
			until := fake.Now().Add(2 * time.Hour)
			if tc.oldStream {
				_, _, changed, err := writer.casHead(t.Context(), s.kv(), verifyHead, func(st *State) (bool, error) {
					st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = revision, stream-1, fake.Now().UnixMilli()
					st.VerifyDeferredUntil = until.UnixMilli()
					return true, nil
				})
				if err != nil || !changed {
					t.Fatalf("writing the stale-stream deferral: changed %v, err %v", changed, err)
				}
				waitHeadCached(t, func(st State) bool { return st.VerifyDeferredUntil == until.UnixMilli() }, s)
			} else {
				deferCached(t, writer, s, revision-tc.below, stream, until)
			}
			beforeDeferral := len(logtest.JSONLines(t, run.logs.String()))
			const looks = verifyTimeoutsPerError + 1
			for range looks {
				fake.Advance(verifyTimeout)
				run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			}
			wait, ok := waiting(run.z)
			if !ok || wait.requested != revision {
				t.Fatalf("listener lost request %d: %+v (%v)", revision, wait, ok)
			}
			infos, warns, errs := 0, 0, 0
			for _, line := range logtest.JSONLines(t, run.logs.String())[beforeDeferral:] {
				switch {
				case line["msg"] == verifyDeferred:
					infos++
					if line["level"] != "INFO" || line["until"] != until.UTC().Format(time.RFC3339Nano) ||
						line["owner"] != verifyHead.Owner || line["repo"] != verifyHead.Repo ||
						line["number"] != verifyHead.Number || line["sha"] != verifyHead.SHA {
						t.Fatalf("incomplete deferral INFO: %+v", line)
					}
				case line["level"] == "WARN":
					warns++
				case line["level"] == "ERROR":
					errs++
				}
			}
			if tc.oldStream || tc.below != 0 {
				if infos != 0 || warns != looks || errs != 1 || wait.timeouts != looks {
					t.Fatalf("an unrelated deferral changed the unanswered timeout count or logs: wait %+v\n%s", wait, run.logs.String())
				}
				return
			}
			if infos != 1 || warns != 0 || errs != 0 || wait.timeouts != 0 {
				t.Fatalf("an active deferral counted a timeout or logged more than one INFO: wait %+v\n%s", wait, run.logs.String())
			}
			linesBefore := len(logtest.JSONLines(t, run.logs.String()))
			extended := until.Add(45 * time.Minute)
			deferCached(t, writer, s, revision, stream, extended)
			fake.Advance(verifyTimeout)
			run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			fake.Advance(verifyTimeout)
			run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			lines := logtest.JSONLines(t, run.logs.String())[linesBefore:]
			if len(lines) != 1 || lines[0]["msg"] != verifyDeferred || lines[0]["until"] != extended.UTC().Format(time.RFC3339Nano) {
				t.Fatalf("extension logged %+v, want one INFO naming %v", lines, extended)
			}
		})
	}
}

func TestAVerifyDeferralDoesNotKeepADeletedRequest(t *testing.T) {
	for _, answered := range []bool{false, true} {
		name := "unanswered"
		if answered {
			name = "answered"
		}
		t.Run(name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			readyHead(t, s)
			run := newVerifyRun(t, s, fake)
			run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			revision, stream := asked(t, run.z), streamOf(t, writer)
			request := listedRequest(t, writer, revision)
			deferCached(t, writer, s, revision, stream, fake.Now().Add(2*time.Hour))
			if answered {
				s.StopWatch()
				if changed, err := writer.MarkVerified(t.Context(), verifyHead, revision, stream); !changed || err != nil {
					t.Fatalf("answer with the cache stopped: changed %v, err %v", changed, err)
				}
			}
			if err := writer.DoneVerifying(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			fake.Advance(verifyTimeout)
			run.z.pass(t.Context(), run.pub, run.logger, fake.Now().UnixMilli())
			st, _ := recordRunsStored(t, s)
			if answered {
				if run.pub.count() != 1 || st.VerifyStopped != "" {
					t.Fatalf("deleted answered request did not publish: %d publications, state %+v", run.pub.count(), st)
				}
			} else if _, ok := waiting(run.z); ok || run.pub.count() != 0 || st.Claim != nil ||
				st.VerifyStopped != st.Hash() || st.VerifyStops != 1 {
				t.Fatalf("deleted unanswered request did not give up: wait %v, state %+v", ok, st)
			}
		})
	}
}

func TestAVerifyDeferralWritesOnlyALaterDeadlineForTheSameRequest(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	ctx := t.Context()
	stream := streamOf(t, writer)
	until := fake.Now().Add(2 * time.Hour)

	if changed, err := writer.MarkDeferred(ctx, verifyHead, 5, stream, until); changed || err != nil {
		t.Fatalf("deferring a missing record: changed %v, err %v", changed, err)
	}
	if _, err := s.kv().Get(verifyRecordKey); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("deferral of a missing record made one: %v", err)
	}
	readyHead(t, s)
	before, _ := recordRunsStored(t, s)
	for _, tc := range []struct {
		name      string
		revision  uint64
		stream    int64
		end       time.Time
		change    bool
		streamErr bool
	}{
		{"initial", 5, stream, until, true, false},
		{"different stream", 8, stream + 1, until, false, true},
		{"older revision", 4, stream, until.Add(time.Hour), false, false},
		{"same end", 5, stream, until, false, false},
		{"earlier end", 5, stream, until.Add(-time.Minute), false, false},
		{"later end", 5, stream, until.Add(time.Minute), true, false},
		{"newer revision with earlier end", 6, stream, until, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, priorRevision := recordRunsStored(t, s)
			fake.Advance(time.Minute)
			changed, err := writer.MarkDeferred(ctx, verifyHead, tc.revision, tc.stream, tc.end)
			if changed != tc.change || (tc.streamErr && !IsStreamChanged(err)) || (!tc.streamErr && err != nil) {
				t.Fatalf("changed %v, err %v; want changed %v, stream refusal %v", changed, err, tc.change, tc.streamErr)
			}
			st, storedRevision := recordRunsStored(t, s)
			if !tc.change && storedRevision != priorRevision {
				t.Fatalf("refused deferral wrote revision %d over %d", storedRevision, priorRevision)
			}
			if tc.change && (storedRevision == priorRevision || st.VerifyHeldRev != tc.revision ||
				st.VerifyHeldStream != stream || st.VerifyHeldAt != fake.Now().UnixMilli() ||
				st.VerifyDeferredUntil != tc.end.UnixMilli()) {
				t.Fatalf("deferral did not write the expected hold and deadline: %+v", st)
			}
			if st.Generation != before.Generation || st.LastEventAt != before.LastEventAt || st.Hash() != before.Hash() {
				t.Fatalf("deferral moved generation, last observation or snapshot: %+v", st)
			}
		})
	}
	if changed, err := writer.MarkHeld(ctx, verifyHead, 5, stream); changed || err != nil {
		t.Fatalf("running-suite hold of an earlier request: changed %v, err %v", changed, err)
	}
	if st, _ := recordRunsStored(t, s); st.VerifyDeferredUntil != until.UnixMilli() {
		t.Fatalf("earlier running-suite hold cleared the deadline: %+v", st)
	}
	if changed, err := writer.MarkHeld(ctx, verifyHead, 6, stream); !changed || err != nil {
		t.Fatalf("running-suite hold after deferral: changed %v, err %v", changed, err)
	}
	if st, _ := recordRunsStored(t, s); st.VerifyDeferredUntil != 0 || st.VerifyHeldRev != 6 {
		t.Fatalf("running-suite hold did not clear the deferral: %+v", st)
	}
	if changed, err := writer.MarkHeld(ctx, verifyHead, 6, stream); changed || err != nil {
		t.Fatalf("unchanged running-suite hold: changed %v, err %v", changed, err)
	}
}

func deferCached(t *testing.T, writer *Writer, s *Store, revision uint64, stream int64, until time.Time) {
	t.Helper()
	if changed, err := writer.MarkDeferred(t.Context(), verifyHead, revision, stream, until); !changed || err != nil {
		t.Fatalf("defer request %d: changed %v, err %v", revision, changed, err)
	}
	waitHeadCached(t, func(st State) bool { return st.VerifyDeferredUntil == until.UnixMilli() }, s)
}
