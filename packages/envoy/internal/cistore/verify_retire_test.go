package cistore

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type retiring struct {
	conn    *natsgo.Conn
	fake    *clocktest.Fake
	s       *Store
	writer  *Store
	z       *summarizer
	pub     *recPub
	logs    *logtest.Buffer
	logger  *logging.Logger
	claimed State
	request listedVerifyRequest
}

func retiringHead(t *testing.T, ttl, idle time.Duration) *retiring {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	h := &retiring{conn: conn, fake: fake, s: openVerifyingStoreWithTTL(t, conn, fake, ttl), pub: &recPub{}, logs: &logtest.Buffer{}}
	h.writer = unwatchedStore(t, conn, stampsOn(t, fake))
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
	written, revision, err := writeStop(t.Context(), h.writer, h.request)
	stopped, stored := recordRunsStored(t, h.s)
	if err != nil || !written || revision != stored {
		t.Fatalf("the stop of request %+v wrote %v at revision %d (%v), and the bucket holds revision %d; want the stop at that revision",
			h.request, written, revision, err, stored)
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
	if err := deleteVerifyRequest(t.Context(), h.writer, h.request.Head, h.request.Revision); err != nil {
		t.Fatalf("delete the retired request: %v", err)
	}
}

func listedRequest(t *testing.T, writer *Store, revision uint64) listedVerifyRequest {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the verify request at revision %d to be listed", revision), func() (listedVerifyRequest, bool) {
		listed, err := listVerifyRequests(t.Context(), writer)
		if err != nil {
			t.Fatalf("list the verify requests: %v", err)
		}
		for _, request := range listed {
			if request.Revision == revision {
				return request, true
			}
		}
		return listedVerifyRequest{}, false
	})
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

// If this test fails because it is brittle, delete it.
func TestARetirementAgainstTheListenersOwnWrites(t *testing.T) {
	t.Parallel()
	t.Run("a refresh during the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		h.fake.Advance(verifyTimeout)
		attempts := 0
		var refreshed State
		h.writer.casHook = func(string) {
			attempts++
			if attempts == 1 {
				h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
				refreshed, _ = recordRunsStored(t, h.s)
			}
		}
		stopped, _ := h.retire(t)
		h.writer.casHook = nil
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
		h.writer.casHook = func(string) {
			attempts++
			if attempts == 1 {
				zb.pass(t.Context(), pubB, loggerB, lapse.UnixMilli())
			}
		}
		stopped, _ := h.retire(t)
		h.writer.casHook = nil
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
		h.writer.casHook = func(string) {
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
		written, revision, err := writeStop(t.Context(), h.writer, h.request)
		h.writer.casHook = nil
		if b == nil {
			t.Fatalf("the stop wrote %v (%v) before it read the record", written, err)
		}
		made, madeRevision := recordRunsStored(t, b)
		wait, held := waiting(zb)
		if !held || made.Claim == nil || made.Claim.ID == h.claimed.Claim.ID || made.Generation != h.claimed.Generation ||
			wait.claimID != made.Claim.ID || wait.requested <= h.request.Revision {
			t.Fatalf("the record made again holds %+v (claim %+v) and its listener wait %+v (held %v); want a new claim of generation %d and a new request",
				made, made.Claim, wait, held, h.claimed.Generation)
		}
		if err != nil || written || revision != 0 {
			t.Fatalf("the old request's stop over the record made again wrote %v at revision %d (%v), want nothing written", written, revision, err)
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
		if written, revision, err := writeStop(t.Context(), h.writer, h.request); err != nil || written || revision != 0 {
			t.Fatalf("the stop of an answered request wrote %v at revision %d (%v), want nothing written", written, revision, err)
		}
		if _, after := recordRunsStored(t, h.s); after != before {
			t.Fatalf("the stop of an answered request wrote the record: revision %d became %d", before, after)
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
		if changed, err := writeAnswer(t.Context(), h.writer, h.request.Head, h.request.Revision, h.request.Stream); err != nil || !changed {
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
		stopped, at := h.retire(t)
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
		h.fake.Set(at.Add(verifyBackoffMax + time.Minute))
		zb.pass(t.Context(), pubB, loggerB, h.fake.Now().UnixMilli())
		h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
		if revision, held := heldRequest(t, h.s); held {
			t.Fatalf("the listeners asked about the retired head again without a new observation: request %d", revision)
		}
		if h.pub.count() != 0 || pubB.count() != 0 {
			t.Fatalf("the listeners published %d and %d settlements after retirement", h.pub.count(), pubB.count())
		}

		if _, err := h.s.Record(t.Context(), recordRunsCheck("ci-ok", 2, "completed", "success", h.fake.Now().Format(time.RFC3339))); err != nil {
			t.Fatalf("record a new check run on the same head: %v", err)
		}
		waitHeadCached(t, func(st State) bool { return st.Hash() != stopped.VerifyStopped }, h.s, b)
		retired := h.request
		h.claim(t)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, b)
		zb.pass(t.Context(), pubB, loggerB, h.fake.Now().UnixMilli())
		if next := h.request; next.ClaimID == retired.ClaimID || next.Episode <= retired.Episode || next.Revision <= retired.Revision {
			t.Fatalf("the observation did not start a new episode: retired %+v, next %+v", retired, next)
		}
		if wait, held := waiting(zb); held {
			t.Fatalf("the second listener also waits on a request after the observation: %+v", wait)
		}
		requireNoErrorLogged(t, "the first listener", h.logs)
		requireNoErrorLogged(t, "the second listener", logsB)
	})

	t.Run("a restart before the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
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
		h.retire(t)
		h.deleteRequest(t)
		waitHeadCached(t, func(st State) bool { return st.Claim == nil }, restarted)
		zr.pass(t.Context(), pubR, loggerR, lapse.UnixMilli())
		h.fake.Advance(verifyBackoffMax + time.Minute)
		zr.pass(t.Context(), pubR, loggerR, h.fake.Now().UnixMilli())
		if wait, held := waiting(zr); held || pubR.count() != 0 {
			t.Fatalf("after the stop the restarted listener holds wait %+v (held %v) and published %d settlements", wait, held, pubR.count())
		}
		requireNoErrorLogged(t, "the restarted listener", logsR)
	})
}
