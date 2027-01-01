package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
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

const foreignSnapshot = "f00d000000000000000000000000000000000000000000000000000000000000"

type retiring struct {
	conn    *natsgo.Conn
	fake    *clocktest.Fake
	s       *Store
	writer  *Writer
	z       *summarizer
	pub     *recPub
	logs    *logtest.Buffer
	logger  *logging.Logger
	claimed State
	request contracts.CIVerifyRequest
}

func retiringHead(t *testing.T, ttl, idle time.Duration) *retiring {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	h := &retiring{conn: conn, fake: fake, s: openVerifyingStoreWithTTL(t, conn, fake, ttl), pub: &recPub{}, logs: &logtest.Buffer{}}
	h.writer = dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	h.logger = logging.NewWithWriter("listener", h.logs)
	h.z = testSummarizer(h.s, 0)
	readyHead(t, h.s)
	fake.Advance(idle)
	h.claim(t)
	return h
}

func (h *retiring) claim(t *testing.T) {
	t.Helper()
	earlier := h.request.Revision
	h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
	wait, held := waiting(h.z)
	h.claimed, _ = recordRunsStored(t, h.s)
	if !held || wait.requested <= earlier || h.claimed.Claim == nil || h.claimed.Claim.ID == "" || !h.claimed.Claim.Verify ||
		wait.claimID != h.claimed.Claim.ID || wait.generation != h.claimed.Generation || h.claimed.Claim.Generation != h.claimed.Generation {
		t.Fatalf("the pass left wait %+v (held %v) and record %+v; want a claim of the record's generation waiting on a request past %d",
			wait, held, h.claimed, earlier)
	}
	h.request = listedRequest(t, h.writer, wait.requested)
	if h.request.Head != verifyHead || h.request.Episode != h.claimed.Generation || h.request.ClaimID != h.claimed.Claim.ID ||
		h.request.Stream != streamOf(t, h.writer) {
		t.Fatalf("Dispatch listed %+v, want the head's request of episode %d naming claim %q in the bucket's stream",
			h.request, h.claimed.Generation, h.claimed.Claim.ID)
	}
}

func (h *retiring) retire(t *testing.T) (State, time.Time) {
	t.Helper()
	at := h.fake.Now()
	outcome, revision, err := h.writer.RetireVerify(t.Context(), h.request)
	stopped, stored := recordRunsStored(t, h.s)
	if err != nil || outcome != RetirementStopped || revision != stored {
		t.Fatalf("the retirement of request %+v answered %v at revision %d (%v), and the bucket holds revision %d; want the stop at that revision",
			h.request, outcome, revision, err, stored)
	}
	return stopped, at
}

func (h *retiring) giveUpClaim(t *testing.T) (State, time.Time) {
	t.Helper()
	at := h.fake.Now()
	claim := h.claimed.Claim
	stopped, marked, err := h.s.stopVerify(verifyRecordKey, claim.Generation, claim.Hash, claim.ID, claim.ClaimedAt, at.UnixMilli())
	if err != nil || !marked {
		t.Fatalf("the listener's give-up of the claim = %v, %v; want it written", marked, err)
	}
	return stopped, at
}

func (h *retiring) deleteRequest(t *testing.T) {
	t.Helper()
	if err := h.writer.DoneVerifying(t.Context(), h.request); err != nil {
		t.Fatalf("delete the retired request: %v", err)
	}
}

func listedRequest(t *testing.T, writer *Writer, revision uint64) contracts.CIVerifyRequest {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("Dispatch to list the verify request at revision %d", revision), func() (contracts.CIVerifyRequest, bool) {
		listed, err := writer.VerifyRequests(t.Context())
		if err != nil {
			t.Fatalf("list the verify requests: %v", err)
		}
		for _, request := range listed {
			if request.Revision == revision {
				return request, true
			}
		}
		return contracts.CIVerifyRequest{}, false
	})
}

func heldRecord(t *testing.T, s *Store) (State, uint64, bool) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyRecordKey)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return State{}, 0, false
	}
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	return st, entry.Revision(), true
}

func changeRecord(t *testing.T, s *Store, what string, change func(*State)) {
	t.Helper()
	if _, changed, err := s.casState(verifyRecordKey, func(st *State) (bool, error) {
		change(st)
		return true, nil
	}); err != nil || !changed {
		t.Fatalf("%s: changed %v, %v", what, changed, err)
	}
}

func deleteRecord(t *testing.T, s *Store) {
	t.Helper()
	if err := s.watcher.KV().WatchHandle().Delete(testnats.Context(t), verifyRecordKey); err != nil {
		t.Fatalf("delete the record: %v", err)
	}
}

func requireNoErrorLogged(t *testing.T, who string, logs *logtest.Buffer) {
	t.Helper()
	if line, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool { return line["level"] == "ERROR" }); found {
		t.Fatalf("%s logged an ERROR, %+v:\n%s", who, line, logs.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestARetiredEpisodeWritesTheListenersGiveUpWithoutARetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		idle    time.Duration
		foreign bool
		retry   time.Duration
	}{
		{name: "first stop", retry: verifyBackoff},
		{name: "another release's snapshot", foreign: true, retry: verifyBackoff},
		{name: "stop for good", idle: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := retiringHead(t, time.Hour, tc.idle)
			if tc.foreign {
				changeRecord(t, h.s, "carry another release's snapshot in the claim", func(st *State) { st.Claim.Hash = foreignSnapshot })
			}
			before, _ := recordRunsStored(t, h.s)
			if tc.foreign && (before.Claim.Hash != foreignSnapshot || before.Hash() == foreignSnapshot) {
				t.Fatalf("the claim carries snapshot %s on a record that hashes to %s; the row needs another release's snapshot", before.Claim.Hash, before.Hash())
			}
			retired, _ := h.retire(t)
			want := before
			want.Claim = nil
			want.Generation = before.Generation + 1
			want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = before.Claim.Hash, 1, 0
			if !reflect.DeepEqual(retired, want) {
				t.Fatalf("the retirement wrote %+v, want %+v: the stop of claim %+v and nothing else", retired, want, before.Claim)
			}

			changeRecord(t, h.s, "put the claimed record back", func(st *State) { *st = before })
			h.claimed = before
			given, at := h.giveUpClaim(t)
			if tc.retry != 0 {
				want.VerifyRetryAt = at.Add(tc.retry).UnixMilli()
			}
			if !reflect.DeepEqual(given, want) {
				t.Fatalf("the listener's give-up wrote %+v, want %+v", given, want)
			}
		})
	}
}

func TestARetirementStopsOnlyTheEpisodeOfItsRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, h *retiring) contracts.CIVerifyRequest
		want   Retirement
		err    error
	}{
		{name: "answered", want: RetirementAnswered, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			answer(t, h.writer, h.request.Revision, h.s)
			return h.request
		}},
		{name: "answered before generation moved", want: RetirementAnswered, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			answer(t, h.writer, h.request.Revision, h.s)
			changeRecord(t, h.s, "move the generation after its answer", func(st *State) { bumpGeneration(st) })
			return h.request
		}},
		{name: "settled", want: RetirementRefused, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			answer(t, h.writer, h.request.Revision, h.s)
			h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
			if st, _ := recordRunsStored(t, h.s); h.pub.count() != 1 || !st.SettledEmitted {
				t.Fatalf("the answer published %d settlements and left %+v; the row needs the head settled", h.pub.count(), st)
			}
			return h.request
		}},
		{name: "no claim ID", want: RetirementRefused, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			changeRecord(t, h.s, "drop the claim's ID", func(st *State) { st.Claim.ID = "" })
			revision, err := h.s.requestVerify(t.Context(), verifyHead, h.claimed.Generation, "")
			if err != nil {
				t.Fatalf("write a request with no claim ID: %v", err)
			}
			request := listedRequest(t, h.writer, revision)
			if request.ClaimID != "" {
				t.Fatalf("Dispatch listed a request written with no claim ID as %+v", request)
			}
			return request
		}},
		{name: "not a verify claim", want: RetirementRefused, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			changeRecord(t, h.s, "make the claim no verify claim", func(st *State) { st.Claim.Verify = false })
			return h.request
		}},
		{name: "claim generation differs", want: RetirementRefused, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			changeRecord(t, h.s, "move only the claim's generation", func(st *State) { st.Claim.Generation++ })
			return h.request
		}},
		{name: "another claim ID", want: RetirementRefused, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			deleteRecord(t, h.s)
			b := openVerifyingStore(t, h.conn, h.fake)
			readyHead(t, b)
			waitHeadCached(t, func(st State) bool { return st.Claim == nil }, b)
			testSummarizer(b, 0).pass(t.Context(), &recPub{}, logging.New("b"), h.fake.Now().UnixMilli())
			made, _ := recordRunsStored(t, b)
			if made.Claim == nil || made.Claim.ID == h.claimed.Claim.ID || made.Generation != h.claimed.Generation ||
				made.Claim.Generation != h.claimed.Generation || made.Hash() != h.claimed.Hash() || storedRequest(t, b) <= h.request.Revision {
				t.Fatalf("the record made again holds %+v (claim %+v); want a new claim of generation %d on snapshot %s and a new request",
					made, made.Claim, h.claimed.Generation, h.claimed.Hash())
			}
			return h.request
		}},
		{name: "generation moved", want: RetirementEnded, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			if _, err := h.s.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
				t.Fatalf("record lint: %v", err)
			}
			if st, _ := recordRunsStored(t, h.s); st.Generation <= h.claimed.Generation || st.Claim == nil || st.Claim.ID != h.claimed.Claim.ID {
				t.Fatalf("the lint run left %+v (claim %+v); the row needs the claim left on a record past generation %d", st, st.Claim, h.claimed.Generation)
			}
			return h.request
		}},
		{name: "claim cleared", want: RetirementEnded, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			changeRecord(t, h.s, "clear the claim", func(st *State) { st.Claim = nil })
			return h.request
		}},
		{name: "record gone", want: RetirementEnded, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			deleteRecord(t, h.s)
			return h.request
		}},
		{name: "stream changed", want: RetirementRefused, err: errStreamChanged, change: func(t *testing.T, h *retiring) contracts.CIVerifyRequest {
			request := h.request
			request.Stream++
			return request
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := retiringHead(t, time.Hour, 0)
			request := tc.change(t, h)
			before, beforeRevision, held := heldRecord(t, h.s)
			outcome, revision, err := h.writer.RetireVerify(t.Context(), request)
			if outcome != tc.want || revision != 0 || !errors.Is(err, tc.err) {
				t.Fatalf("the retirement of %+v answered %v at revision %d (%v); want %v, no revision and error %v", request, outcome, revision, err, tc.want, tc.err)
			}
			after, afterRevision, heldAfter := heldRecord(t, h.s)
			if heldAfter != held || afterRevision != beforeRevision || !reflect.DeepEqual(after, before) {
				t.Fatalf("the retirement wrote the record: revision %d (held %v) became %d (held %v), %+v became %+v",
					beforeRevision, held, afterRevision, heldAfter, before, after)
			}
		})
	}
}

func TestListenerGiveUpsOfOneSnapshotBackOff(t *testing.T) {
	t.Parallel()
	h := retiringHead(t, 24*time.Hour, 0)
	const minute = time.Minute
	for i, backoff := range []time.Duration{5 * minute, 10 * minute, 20 * minute, 30 * minute, 30 * minute} {
		if i > 0 {
			h.claim(t)
		}
		stopped, at := h.giveUpClaim(t)
		retryAt := time.UnixMilli(stopped.VerifyRetryAt)
		if stopped.VerifyStops != i+1 || stopped.VerifyStopped != h.claimed.Claim.Hash || retryAt.Sub(at) != backoff {
			t.Fatalf("stop %d left %d stops of %s until %v after it; want %d of %s, %v after it",
				i+1, stopped.VerifyStops, stopped.VerifyStopped, retryAt.Sub(at), i+1, h.claimed.Claim.Hash, backoff)
		}
		h.deleteRequest(t)
		waitHeadCached(t, func(st State) bool { return st.Claim == nil && st.VerifyStops == i+1 }, h.s)
		h.fake.Set(retryAt.Add(-time.Second))
		h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
		if wait, held := waiting(h.z); held {
			t.Fatalf("a second before stop %d runs out the listener holds wait %+v", i+1, wait)
		}
		h.fake.Set(retryAt)
	}
	if h.pub.count() != 0 {
		t.Fatalf("the listener published %d settlements of episodes it gave up", h.pub.count())
	}
	requireNoErrorLogged(t, "the listener", h.logs)
}

func TestReadHeadReportsAStoppedRecordAsNotCarried(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		idle    time.Duration
		foreign bool
		giveUp  bool
		after   func(t *testing.T, h *retiring, stopped State)
		stopped bool
	}{
		{name: "retired", stopped: true},
		{name: "stopped for good", idle: time.Hour, stopped: true, after: func(t *testing.T, h *retiring, _ State) {
			h.fake.Advance(time.Hour)
		}},
		{name: "another release's snapshot", foreign: true, stopped: true},
		{name: "claimed", after: func(t *testing.T, h *retiring, _ State) {
			if _, err := h.s.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
				t.Fatalf("record a changed snapshot after retirement: %v", err)
			}
			waitHeadCached(t, func(st State) bool { return len(st.Checks) == 2 && st.Claim == nil }, h.s)
			h.claim(t)
			if h.claimed.VerifyStopped == "" || h.claimed.VerifyRetryAt != 0 {
				t.Fatalf("the new claim did not preserve the previous snapshot's final stop fields: %+v", h.claimed)
			}
		}},
		{name: "backoff run out after a give-up", giveUp: true, after: func(t *testing.T, h *retiring, stopped State) {
			h.fake.Set(time.UnixMilli(stopped.VerifyRetryAt))
		}},
		{name: "settled", after: func(t *testing.T, h *retiring, _ State) {
			changeRecord(t, h.s, "mark the record settled", func(st *State) { st.SettledEmitted = true })
		}},
		{name: "overflowed", stopped: true, after: func(t *testing.T, h *retiring, _ State) {
			changeRecord(t, h.s, "mark the record overflowed", func(st *State) { st.Overflowed = true })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := retiringHead(t, time.Hour, tc.idle)
			if tc.foreign {
				changeRecord(t, h.s, "carry another release's snapshot in the claim", func(st *State) { st.Claim.Hash = foreignSnapshot })
			}
			var stopped State
			if tc.giveUp {
				stopped, _ = h.giveUpClaim(t)
			} else {
				stopped, _ = h.retire(t)
			}
			if tc.after != nil {
				tc.after(t, h, stopped)
			}
			st, rev := recordRunsStored(t, h.s)
			record, err := h.writer.ReadHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			if err != nil {
				t.Fatalf("ReadHead: %v", err)
			}
			want := Carriage{Carried: true, Overflowed: st.Overflowed, Created: recordRunsPut(t, h.s)}
			if tc.stopped {
				want = Carriage{Overflowed: st.Overflowed, Stopped: true, Stop: VerifyStop{Revision: rev, Generation: st.Generation, VerifyStopped: st.VerifyStopped, VerifyStops: st.VerifyStops, VerifyRetryAt: st.VerifyRetryAt},
					Stream: streamOf(t, h.writer)}
			}
			if record.Carriage != want {
				t.Fatalf("ReadHead of %+v at %v = %+v, want %+v", st, h.fake.Now(), record.Carriage, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestReadHeadDoesNotPairAnOldStopWithARecreatedStream(t *testing.T) {
	t.Parallel()
	h := retiringHead(t, time.Hour, 0)
	newer, _ := h.retire(t)
	h.deleteRequest(t)
	base := h.writer.store.kv()
	oldStream := streamOf(t, h.writer)
	newer.Overflowed = true
	body, err := json.Marshal(newer)
	if err != nil {
		t.Fatalf("encode the new stream's stopped record: %v", err)
	}
	js, err := h.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("bind JetStream: %v", err)
	}
	recreated := false
	wrapped := &interleavingKV{KeyValue: base.Legacy(), afterGet: func(key string) {
		if key != verifyRecordKey || recreated {
			return
		}
		recreated = true
		if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
			t.Fatalf("delete the bucket between the record and stream reads: %v", err)
		}
		kv := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
			Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
		})
		if _, err := kv.Put(verifyRecordKey, body); err != nil {
			t.Fatalf("store the new stream's stop: %v", err)
		}
	}}
	h.writer.store.kv = func() bus.KeyValue {
		return bus.NewKeyValue(wrapped, base.WatchHandle(), base.Streams())
	}

	record, readErr := h.writer.ReadHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)

	if !recreated {
		t.Fatal("the schedule never replaced the bucket between record and stream reads")
	}
	stream, err := base.ReadStreamState(testnats.Context(t))
	if err != nil || stream.Created.UnixNano() == oldStream {
		t.Fatalf("the schedule did not establish a new stream: %+v, %v", stream, err)
	}
	ofNewStream := record.Stream == stream.Created.UnixNano()
	if readErr == nil && (!record.Stopped || record.Overflowed != ofNewStream) {
		t.Fatalf("ReadHead = %+v, want the new stream's stop, which alone is overflowed, labelled with stream %d, or the old one with %d",
			record.Carriage, stream.Created.UnixNano(), oldStream)
	}
}
