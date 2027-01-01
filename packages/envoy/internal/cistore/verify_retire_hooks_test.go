//go:build testhooks

package cistore

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// If this test fails because it is brittle, delete it.
func TestARetirementAgainstTheListenersOwnWrites(t *testing.T) {
	t.Parallel()
	t.Run("a refresh during the stop", func(t *testing.T) {
		h := retiringHead(t, time.Hour, 0)
		h.fake.Advance(verifyTimeout)
		attempts := 0
		var refreshed State
		h.writer.store.testHooks.casHook = func(string) {
			attempts++
			if attempts == 1 {
				h.z.pass(t.Context(), h.pub, h.logger, h.fake.Now().UnixMilli())
				refreshed, _ = recordRunsStored(t, h.s)
			}
		}
		stopped, _ := h.retire(t)
		h.writer.store.testHooks.casHook = nil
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
		h.writer.store.testHooks.casHook = func(string) {
			attempts++
			if attempts == 1 {
				zb.pass(t.Context(), pubB, loggerB, lapse.UnixMilli())
			}
		}
		stopped, _ := h.retire(t)
		h.writer.store.testHooks.casHook = nil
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
		h.writer.store.testHooks.casHook = func(string) {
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
		h.writer.store.testHooks.casHook = nil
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
