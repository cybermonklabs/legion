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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// foreignSnapshot is a claim's snapshot as a listener of another release computes it, which this
// release's Hash never gives the record: Dispatch's stop marks it as the claim carries it.
const foreignSnapshot = "f00d000000000000000000000000000000000000000000000000000000000000"

// retiring is a head a listener with ENVOY_CI_VERIFY on has claimed and asked about, and
// Dispatch's writer of the same bucket, which has listed the claim's request as its verify loop
// lists it: the listener's connection, store, summary loop and its log, the writer, and the fake
// both stamp on (verifyFake; the writer through WithWriterClock), which the row moves; the record
// as the claim left it, and the claim's request as Dispatch listed it.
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

// retiringHead readies recordRunsHead on a listener's store whose bucket keeps a record for ttl,
// leaves the head quiet for idle on the fake, and has the summary loop claim it and Dispatch's
// writer list the claim's request (claim).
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

// claim has the summary loop pass at the fake's moment, where it claims the head, a new episode,
// and writes the claim's one request, and has Dispatch's writer list that request. The listing
// names the claim's ID and generation and the bucket's stream.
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

// retire is Dispatch's retirement of the claim's request, which must commit: it answers the
// record the stop wrote and the moment it wrote it at.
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

// deleteRequest is Dispatch's delete of the claim's request (DoneVerifying), as it follows a stop
// that committed.
func (h *retiring) deleteRequest(t *testing.T) {
	t.Helper()
	if err := h.writer.DoneVerifying(t.Context(), h.request.Head, h.request.Revision); err != nil {
		t.Fatalf("delete the retired request: %v", err)
	}
}

// listedRequest is the request Dispatch's writer lists at revision (VerifyRequests), once a
// listing reaches it: the watch follows the bucket a moment behind its writes.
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

// heldRecord is recordRunsHead's record as the bucket holds it, with its revision, and whether
// the bucket holds one, read as recordRunsStored reads it.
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

// changeRecord writes change into recordRunsHead's record through s, as a writer of the record
// does, and fails t unless it lands.
func changeRecord(t *testing.T, s *Store, what string, change func(*State)) {
	t.Helper()
	if _, changed, err := s.casState(verifyRecordKey, func(st *State) (bool, error) {
		change(st)
		return true, nil
	}); err != nil || !changed {
		t.Fatalf("%s: changed %v, %v", what, changed, err)
	}
}

// deleteRecord deletes recordRunsHead's record, as the bucket's TTL or a delete does.
func deleteRecord(t *testing.T, s *Store) {
	t.Helper()
	if err := s.watcher.KV().WatchHandle().Delete(testnats.Context(t), verifyRecordKey); err != nil {
		t.Fatalf("delete the record: %v", err)
	}
}

// requireNoErrorLogged fails t where logs holds a line at ERROR.
func requireNoErrorLogged(t *testing.T, who string, logs *logtest.Buffer) {
	t.Helper()
	if line, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool { return line["level"] == "ERROR" }); found {
		t.Fatalf("%s logged an ERROR, %+v:\n%s", who, line, logs.String())
	}
}

// The stop Dispatch writes when it retires an episode (Writer.RetireVerify) is the record the
// listener's own give-up of the same claim writes (stopVerify), field for field, from the same
// record at the same moment: no claim, Generation one past the episode's, the claim's snapshot
// stopped once, and the first backoff ahead. Everything else in the record is as it was, and the
// stop answers the revision it was written at. The stop marks the snapshot the claim carries,
// also where a listener of another release computed it otherwise than this release hashes the
// record (another release's snapshot), and a head whose last observation is the bucket's TTL old
// is stopped for good, VerifyRetryAt zero (stop for good), as the listener stops it.
func TestARetiredEpisodeIsWhatTheListenersGiveUpWrites(t *testing.T) {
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
			retired, at := h.retire(t)
			want := before
			want.Claim = nil
			want.Generation = before.Generation + 1
			want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = before.Claim.Hash, 1, 0
			if tc.retry != 0 {
				want.VerifyRetryAt = at.Add(tc.retry).UnixMilli()
			}
			if !reflect.DeepEqual(retired, want) {
				t.Fatalf("the retirement wrote %+v, want %+v: the stop of claim %+v and nothing else", retired, want, before.Claim)
			}

			// The listener's own give-up of the same claim, from the same record, at the same moment.
			changeRecord(t, h.s, "put the claimed record back", func(st *State) { *st = before })
			if _, marked, err := h.s.stopVerify(verifyRecordKey, before.Generation, before.Claim.Hash, before.Claim.ID, before.Claim.ClaimedAt, at.UnixMilli()); err != nil || !marked {
				t.Fatalf("the listener's give-up of the claim = %v, %v; want it written", marked, err)
			}
			given, _ := recordRunsStored(t, h.s)
			if !reflect.DeepEqual(retired, given) {
				t.Fatalf("the retirement wrote %+v and the listener's give-up %+v; want the same record", retired, given)
			}
		})
	}
}

// A retirement stops only the episode its request asks for, and writes nothing otherwise; it
// answers what it found, and the record is as it was. It refuses where the record holds an answer
// of the request (answered: the listener publishes on it), is settled (settled), carries a claim
// with no ID and the request names none, as a listener that mints no claim ID writes both (no
// claim ID), carries a claim that is no verify claim (not a verify claim), or was deleted and
// created again with the same generation and snapshot, a new claim and a new request (another
// claim ID): the new episode keeps its claim and request. It answers the episode ended, for the
// caller to delete the request, where an observation moved the record's Generation past the
// episode's (generation moved), the record carries no claim (claim cleared), or the bucket holds
// no record (record gone). A request read in another stream of the bucket than the one it is
// held in is refused with an error (stream changed).
func TestARetirementStopsOnlyTheEpisodeOfItsRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		// change changes the record or the request after the claim, and answers the request
		// Dispatch then retires.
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
			if err := h.s.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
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

// A head Dispatch retires at each of five episodes of one snapshot, each a claim the listener took
// once the stop before it ran out with no new observation, is stopped with the listener's own
// backoff: 5, 10, 20, 30 and 30 minutes after each stop, the stop counted once more each time.
// Within each backoff the listener claims nothing, and it claims the head again once the backoff
// runs out. Through all five the listener publishes nothing and logs no ERROR. The bucket keeps a
// record for a day, so no stop of the row is for good.
func TestRetirementsOfOneSnapshotBackOffAsTheListenersGiveUpsDo(t *testing.T) {
	h := retiringHead(t, 24*time.Hour, 0)
	const minute = time.Minute
	for i, backoff := range []time.Duration{5 * minute, 10 * minute, 20 * minute, 30 * minute, 30 * minute} {
		if i > 0 {
			h.claim(t)
		}
		stopped, at := h.retire(t)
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
		t.Fatalf("the listener published %d settlements of retired episodes", h.pub.count())
	}
	requireNoErrorLogged(t, "the listener", h.logs)
}

// A retirement is judged against every write the listeners make of the record, on the record the
// stop replaces. A claim refreshed at its request's timeout (a refresh during the stop), or taken
// over by a restarted listener once it ran out (a takeover during the stop), between the
// retirement's read of the record and its compare-and-swap, keeps its ID and generation, so the
// stop still applies to it; the record deleted and created again there, with the same
// generation, a new claim and a new request (a record made again during the stop), is no episode
// of the request: the stop refuses, and the new claim's own answer publishes it once. An answer
// to the request before the stop (an answer before the stop) makes the stop refuse and the
// listener publish; a stop before the answer (a stop before the answer) leaves the answer nothing
// to authorize, and the authorization point refuses the listener's claim. A listener whose cache
// lags the stop, and finds the request deleted at its timeout (a stale cache), gives the episode up
// and writes and logs nothing. Two listeners caching the head (two listeners), and a restarted
// listener that took the claim over before the stop (a restart before the stop), drop the episode
// with no log and claim nothing within the stop's backoff. No row publishes a retired episode or
// logs an ERROR.
func TestARetirementAgainstTheListenersOwnWrites(t *testing.T) {
	t.Run("a refresh during the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		// The request's timeout, where the listener's look at its wait refreshes the claim.
		h.fake.Advance(verifyTimeout)
		attempts := 0
		var refreshed State
		h.writer.store.casHook = func(string) {
			attempts++
			if attempts == 1 {
				h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
				refreshed, _ = recordRunsStored(t, h.s)
			}
		}
		stopped, _ := h.retire(t)
		h.writer.store.casHook = nil
		if attempts < 2 || refreshed.Claim == nil || refreshed.Claim.ID != h.claimed.Claim.ID ||
			refreshed.Claim.ClaimedAt != h.fake.Now().UnixMilli() || refreshed.Claim.ClaimedAt == h.claimed.Claim.ClaimedAt {
			t.Fatalf("in %d attempts the claim was refreshed to %+v; the row needs the claim %+v refreshed between the stop's read and its write",
				attempts, refreshed.Claim, h.claimed.Claim)
		}
		if stopped.Claim != nil || stopped.Generation != h.claimed.Generation+1 || stopped.VerifyStopped != h.claimed.Claim.Hash {
			t.Fatalf("the stop over the refreshed claim wrote %+v", stopped)
		}
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, h.s)
		h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
		if wait, held := waiting(h.z); held || h.pub.count() != 0 {
			t.Fatalf("after the stop the listener holds wait %+v (held %v) and published %d settlements", wait, held, h.pub.count())
		}
		requireNoErrorLogged(t, "the listener", h.logs)
	})

	t.Run("a takeover during the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		b := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, b)
		zb, pubB, logsB := testSummarizer(b, 0), &recPub{}, &logtest.Buffer{}
		loggerB := logging.NewWithWriter("b", logsB)
		lapse := time.UnixMilli(h.claimed.Claim.ClaimedAt).Add(verifyClaimWindow + claimMargin + time.Minute)
		h.fake.Set(lapse)
		attempts := 0
		h.writer.store.casHook = func(string) {
			attempts++
			if attempts == 1 {
				zb.pass(t.Context(), pubB, loggerB, lapse.UnixMilli())
			}
		}
		stopped, _ := h.retire(t)
		h.writer.store.casHook = nil
		if wait, held := waiting(zb); attempts < 2 || !held || wait.claimID != h.claimed.Claim.ID || wait.claimedAt != lapse.UnixMilli() || wait.requested != h.request.Revision {
			t.Fatalf("in %d attempts the second listener holds wait %+v (held %v); the row needs it to take claim %+v over at %d on request %d between the stop's read and its write",
				attempts, wait, held, h.claimed.Claim, lapse.UnixMilli(), h.request.Revision)
		}
		if stopped.Claim != nil || stopped.Generation != h.claimed.Generation+1 || stopped.VerifyStopped != h.claimed.Claim.Hash {
			t.Fatalf("the stop over the claim taken over wrote %+v", stopped)
		}
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, b)
		zb.pass(t.Context(), pubB, loggerB, lapse.UnixMilli())
		if wait, held := waiting(zb); held || pubB.count() != 0 {
			t.Fatalf("after the stop the second listener holds wait %+v (held %v) and published %d settlements", wait, held, pubB.count())
		}
		requireNoErrorLogged(t, "the second listener", logsB)
	})

	t.Run("a record made again during the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		var b *Store
		var zb *summarizer
		pubB := &recPub{}
		attempts := 0
		h.writer.store.casHook = func(string) {
			attempts++
			if attempts == 1 {
				deleteRecord(t, h.s)
				b = openVerifyingStore(t, h.conn, h.fake)
				readyHead(t, b)
				waitHeadCached(t, func(st State) bool { return st.Claim == nil }, b)
				zb = testSummarizer(b, 0)
				zb.pass(t.Context(), pubB, logging.New("b"), h.fake.Now().UnixMilli())
			}
		}
		outcome, revision, err := h.writer.RetireVerify(t.Context(), h.request)
		h.writer.store.casHook = nil
		if b == nil {
			t.Fatalf("the retirement answered %v (%v) before it read the record", outcome, err)
		}
		made, madeRevision := recordRunsStored(t, b)
		wait, held := waiting(zb)
		if !held || made.Claim == nil || made.Claim.ID == h.claimed.Claim.ID || made.Generation != h.claimed.Generation ||
			wait.claimID != made.Claim.ID || wait.requested <= h.request.Revision {
			t.Fatalf("the record made again holds %+v (claim %+v) and its listener wait %+v (held %v); want a new claim of generation %d and a new request",
				made, made.Claim, wait, held, h.claimed.Generation)
		}
		if err != nil || outcome != RetirementRefused || revision != 0 {
			t.Fatalf("the old request's retirement over the record made again answered %v at revision %d (%v), want refused", outcome, revision, err)
		}
		if after, afterRevision := recordRunsStored(t, b); afterRevision != madeRevision || !reflect.DeepEqual(after, made) || storedRequest(t, b) != wait.requested {
			t.Fatalf("the refused retirement changed the new episode: record %+v at %d, request %d; want %+v at %d and request %d",
				after, afterRevision, storedRequest(t, b), made, madeRevision, wait.requested)
		}
		answer(t, h.writer, wait.requested, b)
		zb.pass(t.Context(), pubB, logging.New("b"), h.fake.Now().UnixMilli())
		if pubB.count() != 1 {
			t.Fatalf("the new episode's answer published %d settlements, want 1", pubB.count())
		}
	})

	t.Run("an answer before the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		answer(t, h.writer, h.request.Revision, h.s)
		_, before := recordRunsStored(t, h.s)
		if outcome, revision, err := h.writer.RetireVerify(t.Context(), h.request); err != nil || outcome != RetirementAnswered || revision != 0 {
			t.Fatalf("the retirement of an answered request answered %v at revision %d (%v), want answered", outcome, revision, err)
		}
		if _, after := recordRunsStored(t, h.s); after != before {
			t.Fatalf("the retirement of an answered request wrote the record: revision %d became %d", before, after)
		}
		h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
		if h.pub.count() != 1 {
			t.Fatalf("the answer published %d settlements, want 1", h.pub.count())
		}
		requireNoErrorLogged(t, "the listener", h.logs)
	})

	t.Run("a stop before the answer", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		wait, _ := waiting(h.z)
		h.retire(t)
		if changed, err := h.writer.MarkVerified(t.Context(), h.request.Head, h.request.Revision, h.request.Stream); err != nil || !changed {
			t.Fatalf("answer the retired request: changed %v, %v", changed, err)
		}
		now := h.fake.Now().UnixMilli()
		if _, held, err := h.s.ClaimStillHeld(verifyRecordKey, wait.generation, wait.hash, wait.claimID, wait.claimedAt, wait.requested, now, 0); err != nil || held {
			t.Fatalf("the authorization point of the retired claim on its answer = %v, %v; want refused", held, err)
		}
		waitHeadCached(t, func(st State) bool { return st.Claim == nil && st.VerifiedRev == h.request.Revision }, h.s)
		h.z.pass(t.Context(), h.pub, h.logger, now)
		if wait, held := waiting(h.z); held || h.pub.count() != 0 {
			t.Fatalf("on the answer after the stop the listener holds wait %+v (held %v) and published %d settlements", wait, held, h.pub.count())
		}
		requireNoErrorLogged(t, "the listener", h.logs)
	})

	t.Run("a stale cache", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		h.s.StopWatch()
		stopped, _ := h.retire(t)
		h.deleteRequest(t)
		if cached, ok := h.s.cached(verifyRecordKey); !ok || cached.Claim == nil {
			t.Fatalf("the stopped cache holds %+v (held %v); the row needs it to hold the claim", cached, ok)
		}
		_, stoppedRevision := recordRunsStored(t, h.s)
		h.fake.Advance(verifyTimeout)
		h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
		after, afterRevision := recordRunsStored(t, h.s)
		if wait, held := waiting(h.z); held || h.pub.count() != 0 || afterRevision != stoppedRevision || !reflect.DeepEqual(after, stopped) {
			t.Fatalf("at the request's timeout the lagging listener holds wait %+v (held %v), published %d settlements and left %+v at %d; want the stop %+v at %d alone",
				wait, held, h.pub.count(), after, afterRevision, stopped, stoppedRevision)
		}
		requireNoErrorLogged(t, "the listener", h.logs)
	})

	t.Run("two listeners", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		b := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, b)
		zb, pubB, logsB := testSummarizer(b, 0), &recPub{}, &logtest.Buffer{}
		loggerB := logging.NewWithWriter("b", logsB)
		stopped, _ := h.retire(t)
		h.deleteRequest(t)
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, h.s, b)
		now := h.fake.Now().UnixMilli()
		h.z.pass(t.Context(), h.pub, h.logger, now)
		zb.pass(t.Context(), pubB, loggerB, now)
		_, heldA := waiting(h.z)
		_, heldB := waiting(zb)
		if heldA || heldB || h.pub.count() != 0 || pubB.count() != 0 {
			t.Fatalf("after the stop the listeners hold waits (%v, %v) and published %d and %d settlements", heldA, heldB, h.pub.count(), pubB.count())
		}
		h.fake.Set(time.UnixMilli(stopped.VerifyRetryAt))
		zb.pass(t.Context(), pubB, loggerB, stopped.VerifyRetryAt)
		renewed, heldB := waiting(zb)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, h.s)
		h.z.pass(t.Context(), h.pub, h.logger, stopped.VerifyRetryAt)
		if _, heldA := waiting(h.z); heldA || !heldB || renewed.generation != stopped.Generation || renewed.requested <= h.request.Revision {
			t.Fatalf("once the stop ran out the first listener holds a wait (%v) and the second %+v (held %v); want the second alone on a new episode of generation %d",
				heldA, renewed, heldB, stopped.Generation)
		}
		requireNoErrorLogged(t, "the first listener", h.logs)
		requireNoErrorLogged(t, "the second listener", logsB)
	})

	t.Run("a restart before the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		// The listener that claimed the head stops for good. One started afresh holds no wait,
		// and takes the claim over once it has run out, keeping its ID and request.
		restarted := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, restarted)
		zr, pubR, logsR := testSummarizer(restarted, 0), &recPub{}, &logtest.Buffer{}
		loggerR := logging.NewWithWriter("restarted", logsR)
		lapse := time.UnixMilli(h.claimed.Claim.ClaimedAt).Add(verifyClaimWindow + claimMargin + time.Minute)
		h.fake.Set(lapse)
		zr.pass(t.Context(), pubR, loggerR, lapse.UnixMilli())
		if wait, held := waiting(zr); !held || wait.claimID != h.claimed.Claim.ID || wait.requested != h.request.Revision {
			t.Fatalf("the restarted listener holds wait %+v (held %v); want claim %q taken over on request %d", wait, held, h.claimed.Claim.ID, h.request.Revision)
		}
		stopped, _ := h.retire(t)
		h.deleteRequest(t)
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, restarted)
		zr.pass(t.Context(), pubR, loggerR, lapse.UnixMilli())
		zr.pass(t.Context(), pubR, loggerR, time.UnixMilli(stopped.VerifyRetryAt).Add(-time.Second).UnixMilli())
		if wait, held := waiting(zr); held || pubR.count() != 0 {
			t.Fatalf("after the stop the restarted listener holds wait %+v (held %v) and published %d settlements", wait, held, pubR.count())
		}
		requireNoErrorLogged(t, "the restarted listener", logsR)
	})
}

// CarriesHead reports a stopped record as not carried, whatever it holds, and stopped, with the
// four stop fields and KV revision a clear is guarded on, as the record holds them, and the bucket's
// stream they were read in: a record Dispatch stopped (retired), one stopped for good (stopped for
// good, still stopped an hour past its stop), and one whose claim carried another release's
// snapshot (another release's snapshot), which a stop holds without a hash of the record. A
// record whose claim waits (claimed), a stop whose backoff has run out (backoff run out), a
// stopped record since settled (settled) are not stopped, and carry their head as their runs say.
// An overflowed record with an active stop still reports its overflow as well as its stop.
func TestCarriesHeadReportsAStoppedRecordAsNotCarried(t *testing.T) {
	for _, tc := range []struct {
		name    string
		idle    time.Duration
		foreign bool
		after   func(t *testing.T, h *retiring, stopped State)
		stopped bool
	}{
		{name: "retired", stopped: true},
		{name: "stopped for good", idle: time.Hour, stopped: true, after: func(t *testing.T, h *retiring, _ State) {
			h.fake.Advance(time.Hour)
		}},
		{name: "another release's snapshot", foreign: true, stopped: true},
		{name: "claimed", after: func(t *testing.T, h *retiring, _ State) {
			if err := h.s.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
				t.Fatalf("record a changed snapshot within the stop's backoff: %v", err)
			}
			waitHeadCached(t, func(st State) bool { return len(st.Checks) == 2 && st.Claim == nil }, h.s)
			h.claim(t)
			if h.claimed.VerifyStopped == "" || h.claimed.VerifyRetryAt <= h.fake.Now().UnixMilli() {
				t.Fatalf("the new claim lost the active stop fields: %+v", h.claimed)
			}
		}},
		{name: "backoff run out", after: func(t *testing.T, h *retiring, stopped State) {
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
			stopped, _ := h.retire(t)
			if tc.after != nil {
				tc.after(t, h, stopped)
			}
			st, rev := recordRunsStored(t, h.s)
			carriage, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			if err != nil {
				t.Fatalf("CarriesHead: %v", err)
			}
			want := Carriage{Carried: true, Overflowed: st.Overflowed, Created: recordRunsPut(t, h.s)}
			if tc.stopped {
				want = Carriage{Overflowed: st.Overflowed, Stopped: true, Stop: VerifyStop{Revision: rev, Generation: st.Generation, VerifyStopped: st.VerifyStopped, VerifyStops: st.VerifyStops, VerifyRetryAt: st.VerifyRetryAt},
					Stream: streamOf(t, h.writer)}
			}
			if carriage != want {
				t.Fatalf("CarriesHead of %+v at %v = %+v, want %+v", st, h.fake.Now(), carriage, want)
			}
		})
	}
}

// A clear of the stop Dispatch read (Writer.CarriesHead) empties the record's VerifyStopped,
// VerifyStops and VerifyRetryAt and changes nothing else of it, Generation and LastEventAt among
// them. The record then carries its head again, and the listener claims the head at once, well
// within the stop's backoff, as a new episode with a request of its own, whose answer publishes
// it once.
func TestAClearEmptiesTheStopsThreeFieldsAndNothingElse(t *testing.T) {
	h := retiringHead(t, time.Hour, 0)
	h.retire(t)
	h.deleteRequest(t)
	waitHeadCached(t, func(st State) bool { return st.Claim == nil }, h.s)
	h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
	stopped, revision := recordRunsStored(t, h.s)
	carriage, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	if err != nil || !carriage.Stopped {
		t.Fatalf("CarriesHead of the stopped record = %+v (%v), want it stopped", carriage, err)
	}
	if cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, carriage.Stop, carriage.Stream); err != nil || !cleared {
		t.Fatalf("clear the stop read as %+v = %v, %v; want cleared", carriage.Stop, cleared, err)
	}
	after, afterRevision := recordRunsStored(t, h.s)
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if afterRevision <= revision || !reflect.DeepEqual(after, want) {
		t.Fatalf("the clear left %+v at revision %d, want %+v past revision %d", after, afterRevision, want, revision)
	}
	if carriage, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA); err != nil || carriage != (Carriage{Carried: true, Created: recordRunsPut(t, h.s)}) {
		t.Fatalf("CarriesHead of the cleared record = %+v (%v), want carried", carriage, err)
	}

	waitHeadCached(t, func(st State) bool { return st.VerifyStopped == "" }, h.s)
	h.claim(t)
	if h.claimed.Generation != after.Generation || h.fake.Now().UnixMilli() >= stopped.VerifyRetryAt {
		t.Fatalf("the listener claimed generation %d at %v; want the cleared record's generation %d claimed within the stop's backoff, before %d",
			h.claimed.Generation, h.fake.Now(), after.Generation, stopped.VerifyRetryAt)
	}
	answer(t, h.writer, h.request.Revision, h.s)
	h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
	if h.pub.count() != 1 {
		t.Fatalf("the new episode's answer published %d settlements, want 1", h.pub.count())
	}
	requireNoErrorLogged(t, "the listener", h.logs)
}

// A clear preserves even a schema stamp dropped by an older writer. It is not an observation
// and must not change the record's admission or debounce while removing the stop.
func TestAClearPreservesAnOlderRecordsSchema(t *testing.T) {
	h := retiringHead(t, time.Hour, 0)
	stopped, _ := h.retire(t)
	stopped.Schema = 0
	value, err := json.Marshal(stopped)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.writer.store.kv().Put(verifyRecordKey, value); err != nil {
		t.Fatalf("write the stop with its schema stamp dropped: %v", err)
	}
	read, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	if err != nil || !read.Stopped {
		t.Fatalf("read the stop with no schema stamp: %+v, %v", read, err)
	}
	if cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, read.Stop, read.Stream); err != nil || !cleared {
		t.Fatalf("clear the stop with no schema stamp: %v, %v", cleared, err)
	}
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	after, _ := recordRunsStored(t, h.s)
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("the clear changed more than the three stop fields: got %+v, want %+v", after, want)
	}
}

// A clear refuses, and writes nothing, unless the record holds the very stop the caller read: with
// one of the four stop fields or the KV revision other than the record's (each guard value), with
// any intervening write, a claim taken since the stop's backoff ran out (a claim taken since),
// the record settled since (settled since), and a stop written since, which moved Generation (a newer stop), also one
// that repeats the three Verify fields of the stop read after another clear, a claim and a stop
// for good (a stop that repeats the three values). A stop read in another stream of the bucket
// than the one it is held in is refused with an error (another stream), and a record the bucket no
// longer holds is cleared nothing (record gone).
func TestAClearRefusesAStopItDidNotRead(t *testing.T) {
	// stoppedHead is a head Dispatch retired, after a quiet idle, and the stop as CarriesHead read
	// it.
	stoppedHead := func(t *testing.T, idle time.Duration) (*retiring, Carriage) {
		t.Helper()
		h := retiringHead(t, time.Hour, idle)
		h.retire(t)
		h.deleteRequest(t)
		carriage, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
		if err != nil || !carriage.Stopped {
			t.Fatalf("CarriesHead of the stopped record = %+v (%v), want it stopped", carriage, err)
		}
		return h, carriage
	}
	// refused clears stop, read in stream, and fails t unless the clear refuses, with wantErr, and
	// writes nothing.
	refused := func(t *testing.T, h *retiring, stop VerifyStop, stream int64, wantErr error) {
		t.Helper()
		before, beforeRevision, held := heldRecord(t, h.s)
		cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, stop, stream)
		if cleared || !errors.Is(err, wantErr) {
			t.Fatalf("the clear of %+v in stream %d = %v, %v; want refused with error %v", stop, stream, cleared, err, wantErr)
		}
		after, afterRevision, heldAfter := heldRecord(t, h.s)
		if heldAfter != held || afterRevision != beforeRevision || !reflect.DeepEqual(after, before) {
			t.Fatalf("the refused clear wrote the record: revision %d (held %v) became %d (held %v), %+v became %+v",
				beforeRevision, held, afterRevision, heldAfter, before, after)
		}
	}

	t.Run("each guard value", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		for name, change := range map[string]func(*VerifyStop){
			"Revision":      func(stop *VerifyStop) { stop.Revision++ },
			"zero Revision": func(stop *VerifyStop) { stop.Revision = 0 },
			"Generation":    func(stop *VerifyStop) { stop.Generation++ },
			"VerifyStopped": func(stop *VerifyStop) { stop.VerifyStopped = foreignSnapshot },
			"VerifyStops":   func(stop *VerifyStop) { stop.VerifyStops++ },
			"VerifyRetryAt": func(stop *VerifyStop) { stop.VerifyRetryAt++ },
			"FormerHead":    func(stop *VerifyStop) { stop.FormerHead = !stop.FormerHead },
		} {
			stop := read.Stop
			change(&stop)
			t.Run(name, func(t *testing.T) { refused(t, h, stop, read.Stream, nil) })
		}
	})

	t.Run("any write between read and clear", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		changeRecord(t, h.s, "move an unrelated field", func(st *State) { st.LastEventAt++ })
		newer, revision := recordRunsStored(t, h.s)
		if revision == read.Stop.Revision || stopOf(newer, read.Stop.Revision) != read.Stop ||
			newer.Claim != nil || newer.SettledEmitted {
			t.Fatalf("the unrelated write left %+v at revision %d; want the stop %+v unchanged at a newer revision",
				newer, revision, read.Stop)
		}
		refused(t, h, read.Stop, read.Stream, nil)
	})

	t.Run("a claim taken since", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, h.s)
		h.fake.Set(time.UnixMilli(read.Stop.VerifyRetryAt))
		h.claim(t)
		if stop := stopOf(h.claimed, read.Stop.Revision); stop != read.Stop {
			t.Fatalf("the claim left the stop %+v; the row needs the stop read, %+v", stop, read.Stop)
		}
		refused(t, h, read.Stop, read.Stream, nil)
	})

	t.Run("settled since", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		changeRecord(t, h.s, "mark the record settled", func(st *State) { st.SettledEmitted = true })
		refused(t, h, read.Stop, read.Stream, nil)
	})

	t.Run("a newer stop", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, h.s)
		h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
		h.fake.Set(time.UnixMilli(read.Stop.VerifyRetryAt))
		h.claim(t)
		newer, _ := h.retire(t)
		if newer.Generation == read.Stop.Generation || newer.VerifyStops != read.Stop.VerifyStops+1 {
			t.Fatalf("the newer stop wrote %+v; the row needs a stop past %+v", newer, read.Stop)
		}
		refused(t, h, read.Stop, read.Stream, nil)
	})

	t.Run("a stop that repeats the three values", func(t *testing.T) {
		h, read := stoppedHead(t, time.Hour)
		if read.Stop.VerifyStops != 1 || read.Stop.VerifyRetryAt != 0 {
			t.Fatalf("the stop read is %+v; the row needs a first stop for good", read.Stop)
		}
		if cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, read.Stop, read.Stream); err != nil || !cleared {
			t.Fatalf("another clear of the stop = %v, %v; want cleared", cleared, err)
		}
		waitHeadCached(t, func(st State) bool { return st.Claim == nil && st.VerifyStopped == "" }, h.s)
		h.claim(t)
		repeated, _ := h.retire(t)
		if repeated.VerifyStopped != read.Stop.VerifyStopped || repeated.VerifyStops != read.Stop.VerifyStops ||
			repeated.VerifyRetryAt != read.Stop.VerifyRetryAt || repeated.Generation == read.Stop.Generation {
			t.Fatalf("the stop after the clear wrote %+v; the row needs the three values of %+v under another generation", repeated, read.Stop)
		}
		refused(t, h, read.Stop, read.Stream, nil)
	})

	t.Run("another stream", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		refused(t, h, read.Stop, read.Stream+1, errStreamChanged)
	})

	t.Run("record gone", func(t *testing.T) {
		h, read := stoppedHead(t, 0)
		deleteRecord(t, h.s)
		refused(t, h, read.Stop, read.Stream, nil)
	})
}

// The bucket can be replaced between a reader's read of a stopped record and its read of the
// stream's identity: for ReadHead, after its record Get but before its STREAM.INFO; for
// CarriesHead, which reads the stream's identity first, after that STREAM.INFO but before its
// leader read of the record. An old record may keep the old stream as its fence, which the clear
// refuses; it must never be labelled with the new stream, since its generation and three stop
// values can all repeat there. The new record's overflow flag makes a fresh read distinguishable
// from the old record without changing any of the clear's guard values. CarriesHead also makes no
// plain Get of the record: it reads each record from the stream's leader, as its doc says; at main
// CarriesHead is ReadHead, whose first read of the record is a plain Get.
func TestCarriesHeadDoesNotPairAnOldStopWithARecreatedStream(t *testing.T) {
	for _, reader := range []struct {
		name string
		// wrap is the legacy handle the reader reads through, which runs replace once, at the
		// point of its read the row names, and got after each plain Get that answers.
		wrap      func(base bus.KeyValue, replace, got func(key string)) natsgo.KeyValue
		read      func(w *Writer) (Carriage, error)
		plainGets bool
	}{
		{"ReadHead, after its record Get", func(base bus.KeyValue, replace, got func(key string)) natsgo.KeyValue {
			return &interleavingKV{KeyValue: base.Legacy(), afterGet: func(key string) { got(key); replace(key) }}
		}, func(w *Writer) (Carriage, error) {
			record, err := w.ReadHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			return record.Carriage, err
		}, true},
		{"CarriesHead, before its leader read of the record", func(base bus.KeyValue, replace, got func(key string)) natsgo.KeyValue {
			return &afterLeaderKV{KeyValue: &interleavingKV{KeyValue: base.Legacy(), afterGet: got}, leader: base, before: replace}
		}, func(w *Writer) (Carriage, error) {
			return w.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
		}, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			h := retiringHead(t, time.Hour, 0)
			stopped, _ := h.retire(t)
			h.deleteRequest(t)
			base := h.writer.store.kv()
			oldStream := streamOf(t, h.writer)
			newer := stopped
			newer.Overflowed = true
			body, err := json.Marshal(newer)
			if err != nil {
				t.Fatalf("encode the new stream's stopped record: %v", err)
			}
			js, err := h.conn.JetStream()
			if err != nil {
				t.Fatalf("bind JetStream: %v", err)
			}
			recreated := false
			var madeRevision uint64
			plainGets := 0
			wrapped := reader.wrap(base, func(key string) {
				if key != verifyRecordKey || recreated {
					return
				}
				recreated = true
				if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
					t.Fatalf("delete the bucket between the record and stream reads: %v", err)
				}
				testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
					Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour,
				})
				kv, err := js.KeyValue(bus.CIStateBucket)
				if err != nil {
					t.Fatalf("bind the recreated bucket: %v", err)
				}
				madeRevision, err = kv.Put(verifyRecordKey, body)
				if err != nil {
					t.Fatalf("store the new stream's matching stop: %v", err)
				}
			}, func(key string) {
				if key == verifyRecordKey {
					plainGets++
				}
			})
			h.writer.store.kv = func() bus.KeyValue {
				return bus.NewKeyValue(wrapped, base.WatchHandle(), base.Streams())
			}

			carriage, readErr := reader.read(h.writer)

			if !recreated {
				t.Fatal("the schedule never replaced the bucket between record and stream reads")
			}
			if !reader.plainGets && plainGets != 0 {
				t.Fatalf("the reader made %d plain Gets of the record, want none: it reads each record from the stream's leader", plainGets)
			}
			h.writer.store.kv = func() bus.KeyValue { return base }
			stream, err := base.ReadStreamState(testnats.Context(t))
			if err != nil || stream.Created.UnixNano() == oldStream {
				t.Fatalf("the schedule did not establish a new stream: %+v, %v", stream, err)
			}
			// A reader may refuse the mixed read, retain the old stream fence, or read the new record
			// afresh. Only the last of those can return the new stream with its new overflow evidence.
			freshPair := readErr == nil && carriage.Stopped && carriage.Stream == stream.Created.UnixNano() && carriage.Overflowed
			if readErr == nil && !freshPair {
				cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, carriage.Stop, carriage.Stream)
				if err == nil && cleared {
					t.Fatalf("the reader paired the record (overflowed %v) with stream %d and cleared that stream's newer stop; old stream %d, new record %+v",
						carriage.Overflowed, carriage.Stream, oldStream, newer)
				}
			}
			after, revision, held := heldRecord(t, h.s)
			if !held || revision != madeRevision || !reflect.DeepEqual(after, newer) {
				t.Fatalf("the mixed read changed the new stream's stop: %+v at %d (held %v), want %+v at %d",
					after, revision, held, newer, madeRevision)
			}
		})
	}
}

// A clear clears the stop it read and no later one, also across a record the bucket deleted and
// created again: the new record starts again at generation zero, so its first stop can repeat the
// generation and the three values of the stop Dispatch read before the delete, in the same
// stream. That later stop must win over the earlier read's clear.
func TestAClearRefusesAStopOfARecordCreatedAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		// idle is how long the head stays quiet before each stop: an hour, the bucket's TTL,
		// makes each a first stop for good (VerifyRetryAt 0); zero repeats VerifyRetryAt only
		// at the same clock millisecond.
		idle time.Duration
	}{
		{"first stops for good an hour apart", time.Hour},
		{"first stops at one clock millisecond", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := retiringHead(t, time.Hour, tc.idle)
			h.retire(t)
			h.deleteRequest(t)
			read, err := h.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			if err != nil || !read.Stopped {
				t.Fatalf("CarriesHead of the stopped record = %+v (%v), want it stopped", read, err)
			}
			waitHeadCached(t, func(st State) bool { return st.Claim == nil }, h.s)
			h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())

			// Between Dispatch's read and its clear, the record expires and is created again,
			// claimed, asked about and retired.
			firstClaim := h.claimed.Claim.ID
			deleteRecord(t, h.s)
			readyHead(t, h.s)
			waitHeadCached(t, func(st State) bool { return st.Claim == nil && st.VerifyStopped == "" }, h.s)
			h.fake.Advance(tc.idle)
			h.claim(t)
			newer, _ := h.retire(t)
			h.deleteRequest(t)
			_, newerRevision := recordRunsStored(t, h.s)
			if h.claimed.Claim.ID == firstClaim || newer.Generation != read.Stop.Generation ||
				newer.VerifyStopped != read.Stop.VerifyStopped || newer.VerifyStops != read.Stop.VerifyStops ||
				newer.VerifyRetryAt != read.Stop.VerifyRetryAt || read.Stop.Revision == 0 ||
				newerRevision == read.Stop.Revision || streamOf(t, h.writer) != read.Stream {
				t.Fatalf("the row needs a new claim (%q, was %q) whose stop %+v repeats the stop read, %+v, in stream %d",
					h.claimed.Claim.ID, firstClaim, stopOf(newer, newerRevision), read.Stop, read.Stream)
			}

			cleared, err := h.writer.ClearVerifyStop(t.Context(), verifyHead, read.Stop, read.Stream)
			after, afterRevision := recordRunsStored(t, h.s)
			if err != nil || cleared || afterRevision != newerRevision || !reflect.DeepEqual(after, newer) {
				t.Fatalf("the clear of the stop read before the record was created again = %v (%v) and left revision %d %+v; want refused, the newer stop at revision %d %+v",
					cleared, err, afterRevision, stopOf(after, afterRevision), newerRevision, stopOf(newer, newerRevision))
			}
		})
	}
}
