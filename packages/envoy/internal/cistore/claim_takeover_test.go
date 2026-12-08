package cistore

import (
	"context"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// lapsedClaim is a head that a listener with ENVOY_CI_VERIFY on has claimed and asked about, and
// whose claim then runs out: the listener's connection, store and summary loop, Dispatch's writer
// of the same bucket, and the fake every store of the row stamps on (verifyFake, stampsOn); the
// record as the claim left it, and the claim's one verify request, which no answer has reached;
// and lapse, a moment past the claim's window and its margin, read from the moment the store
// stamped the claim, at which no listener holds the claim live any more.
type lapsedClaim struct {
	conn    *natsgo.Conn
	s       *Store
	writer  *Writer
	fake    *clocktest.Fake
	z       *summarizer
	pub     *recPub
	claimed State
	request uint64
	lapse   time.Time
}

// claimThatRunsOut readies the head, has the summary loop claim it and write the claim's one
// request at the fake's moment, and leaves the fake there: the row moves it to lapse.
func claimThatRunsOut(t *testing.T) *lapsedClaim {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	h := &lapsedClaim{conn: conn, s: openVerifyingStore(t, conn, fake), writer: dispatchWriter(t, conn), fake: fake, pub: &recPub{}}
	readyHead(t, h.s)
	h.z = testSummarizer(h.s, 0)
	h.z.pass(h.pub, logging.New("test"), fake.Now().UnixMilli())
	h.request = asked(t, h.z)
	h.claimed, _ = recordRunsStored(t, h.s)
	if h.claimed.Claim == nil || h.claimed.Claim.Generation != h.claimed.Generation || h.pub.count() != 0 {
		t.Fatalf("the first pass left the record %+v and published %d settlements; want a claim of its generation and none", h.claimed, h.pub.count())
	}
	h.lapse = time.UnixMilli(h.claimed.Claim.ClaimedAt).Add(verifyClaimWindow + claimMargin + time.Minute)
	return h
}

// requireTakenAgain fails t unless z waits on the claim's one request again, the bucket holds that
// request as it was first written, and the record, read through s, carries the claim of its
// generation as z took it again at the lapse: no request written, no generation moved.
func (h *lapsedClaim) requireTakenAgain(t *testing.T, z *summarizer, s *Store, who string) {
	t.Helper()
	wait, held := waiting(z)
	stored := storedRequest(t, s)
	if !held || wait.claimID != h.claimed.Claim.ID || wait.generation != h.claimed.Generation || wait.requested != h.request || stored != h.request {
		t.Fatalf("after %s the loop holds wait %+v (held %v) and the bucket the head's request at %d; want the claim of generation %d waiting on its one request at %d, none written",
			who, wait, held, stored, h.claimed.Generation, h.request)
	}
	st, _ := recordRunsStored(t, s)
	if st.Generation != h.claimed.Generation || st.Claim == nil || st.Claim.Generation != h.claimed.Generation ||
		st.Claim.ID != h.claimed.Claim.ID || st.Claim.ClaimedAt != h.lapse.UnixMilli() || wait.claimedAt != st.Claim.ClaimedAt {
		t.Fatalf("after %s the record holds generation %d and claim %+v, and the wait names ClaimedAt %d; want the claim of generation %d taken at %d",
			who, st.Generation, st.Claim, wait.claimedAt, h.claimed.Generation, h.lapse.UnixMilli())
	}
}

// A claim that runs out keeps its request. A head waits on its claim's one verify request, which
// Dispatch has not answered, and the claim then runs out its window and its margin with no
// listener holding it live. Where no observation has changed the record since, the claim taken
// again waits on that request and writes none, and Dispatch's answer to it publishes the head with
// no new observation: taken again by the listener whose summary loop made no pass through the
// lapse (stall), and by a listener that restarted, which holds no wait of its own and takes the
// claim over (restart). A refresh at the first unanswered timeout keeps the claim's ID and request
// under a new ClaimedAt, and a listener that restarted after it takes the refreshed claim over
// once that runs out, waits on the same request and publishes on its answer (refresh-then-restart).
// A claim whose ID an older writer dropped adopts no request. Reclaim moves its generation,
// and the restarted listener claims it with a fresh ID and request. The old answer publishes
// nothing, and the new answer publishes once (dropped-ID). A run that changes the record during the lapse
// ends the episode, though the bucket still holds its request: a listener that restarted claims
// the changed record with a new request, not the old one, which asks for an earlier episode, and
// the answer to the old one publishes nothing (changed). Where a second listener takes the lapsed
// claim over, the first listener's authorization read refuses the claim as that listener last
// wrote it, and only the second publishes on the answer (two-listener). Each row's stores stamp on
// one fake, which the row moves to the lapse before the passes that find the claim run out.
func TestAClaimThatRunsOutKeepsItsRequest(t *testing.T) {
	t.Run("stall", func(t *testing.T) {
		h := claimThatRunsOut(t)
		// The loop makes no pass from its claim until the lapse, and no observation arrives.
		h.fake.Set(h.lapse)
		h.z.pass(h.pub, logging.New("test"), h.lapse.UnixMilli())
		h.requireTakenAgain(t, h.z, h.s, "the loop's first pass after the stall")
		if h.pub.count() != 0 {
			t.Fatalf("published %d settlements after the stall, before any answer", h.pub.count())
		}

		answer(t, h.writer, h.request, h.s)
		h.z.pass(h.pub, logging.New("test"), h.lapse.UnixMilli())
		if h.pub.count() != 1 {
			t.Fatalf("Dispatch's answer to the claim's one request %d, after the stall, published %d settlements, want 1", h.request, h.pub.count())
		}
	})

	t.Run("restart", func(t *testing.T) {
		h := claimThatRunsOut(t)
		// The listener that claimed the head stops for good. A listener started afresh opens a
		// store of its own on the bucket, whose loop holds no wait.
		restarted := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, restarted)
		z, pub := testSummarizer(restarted, 0), &recPub{}
		h.fake.Set(h.lapse)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		h.requireTakenAgain(t, z, restarted, "the restarted listener's first pass")
		if pub.count() != 0 {
			t.Fatalf("the restarted listener published %d settlements before any answer", pub.count())
		}

		answer(t, h.writer, h.request, restarted)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		if pub.count() != 1 {
			t.Fatalf("Dispatch's answer to the claim's one request %d published %d settlements from the restarted listener, want 1", h.request, pub.count())
		}
	})

	t.Run("refresh-then-restart", func(t *testing.T) {
		h := claimThatRunsOut(t)
		h.fake.Advance(verifyTimeout)
		h.z.pass(h.pub, logging.New("test"), h.fake.Now().UnixMilli())
		refreshed, _ := recordRunsStored(t, h.s)
		wait, held := waiting(h.z)
		if !held || refreshed.Claim == nil || refreshed.Claim.ID != h.claimed.Claim.ID ||
			refreshed.Claim.ClaimedAt == h.claimed.Claim.ClaimedAt || wait.claimedAt != refreshed.Claim.ClaimedAt ||
			wait.requested != h.request || storedRequest(t, h.s) != h.request || h.pub.count() != 0 {
			t.Fatalf("the refresh left claim %+v and wait %+v (held %v), with %d publications; want the same ID and request under a refreshed holder",
				refreshed.Claim, wait, held, h.pub.count())
		}
		h.claimed = refreshed
		h.lapse = time.UnixMilli(refreshed.Claim.ClaimedAt).Add(verifyClaimWindow + claimMargin + time.Minute)

		restarted := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool {
			return st.Claim != nil && st.Claim.ClaimedAt == refreshed.Claim.ClaimedAt
		}, restarted)
		z, pub := testSummarizer(restarted, 0), &recPub{}
		h.fake.Set(h.lapse)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		h.requireTakenAgain(t, z, restarted, "the restart after a refresh")
		if pub.count() != 0 {
			t.Fatalf("the restarted listener published %d settlements before any answer", pub.count())
		}

		answer(t, h.writer, h.request, restarted)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		if pub.count() != 1 {
			t.Fatalf("the original request %d's answer after refresh and restart published %d settlements, want 1", h.request, pub.count())
		}
	})

	t.Run("dropped-ID", func(t *testing.T) {
		h := claimThatRunsOut(t)
		if _, changed, err := h.s.casState(verifyRecordKey, func(st *State) (bool, error) {
			st.Claim.ID = ""
			return true, nil
		}); err != nil || !changed {
			t.Fatalf("drop the claim ID as an older writer does: changed %v, error %v", changed, err)
		}
		restarted := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil && st.Claim.ID == "" }, restarted)
		if stored := storedRequest(t, restarted); stored != h.request {
			t.Fatalf("dropping the claim ID changed its old request from %d to %d", h.request, stored)
		}

		z, pub := testSummarizer(restarted, 0), &recPub{}
		h.fake.Set(h.lapse)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		renewed := asked(t, z)
		st, _ := recordRunsStored(t, restarted)
		if st.Generation <= h.claimed.Generation || st.Claim == nil || st.Claim.ID == "" ||
			st.Claim.Generation != st.Generation || st.Claim.ID == h.claimed.Claim.ID ||
			st.Claim.ClaimedAt != h.lapse.UnixMilli() || renewed <= h.request || storedRequest(t, restarted) != renewed {
			t.Fatalf("reclaiming an unidentified claim left claim %+v at generation %d and request %d; want a fresh ID and request past %d in a generation past %d",
				st.Claim, st.Generation, renewed, h.request, h.claimed.Generation)
		}

		answer(t, h.writer, h.request, restarted)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		if pub.count() != 0 {
			t.Fatalf("the unidentified claim adopted the old request %d's answer and published %d settlements", h.request, pub.count())
		}
		answer(t, h.writer, renewed, restarted)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		if pub.count() != 1 {
			t.Fatalf("the new request %d's answer published %d settlements, want 1", renewed, pub.count())
		}
	})

	t.Run("changed", func(t *testing.T) {
		h := claimThatRunsOut(t)
		// The listener that claimed the head stops for good, and its request stays in the bucket.
		// A listener started afresh opens a store of its own on the bucket and records a run that
		// changes the record during the lapse.
		restarted := openVerifyingStore(t, h.conn, h.fake)
		h.fake.Set(h.lapse)
		if err := restarted.Record(context.Background(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
			t.Fatalf("record lint: %v", err)
		}
		waitCacheChecks(t, restarted, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
		if stored, held := heldRequest(t, restarted); !held || stored != h.request {
			t.Fatalf("before the restarted listener claims the changed record, its request = %d (held %v); want the old request at %d",
				stored, held, h.request)
		}
		// Let the restarted listener release the invalidated claim and claim the changed record.
		z, pub := testSummarizer(restarted, 0), &recPub{}
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		renewed := asked(t, z)
		if stored := storedRequest(t, restarted); renewed <= h.request || stored != renewed {
			t.Fatalf("after the lint run the restarted listener's loop waits at %d and the bucket holds the head's request at %d; want a new request past the old one at %d", renewed, stored, h.request)
		}

		answer(t, h.writer, h.request, restarted)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		if pub.count() != 0 {
			t.Fatalf("the answer to the old request %d, from before the lint run, published %d settlements", h.request, pub.count())
		}
		answer(t, h.writer, renewed, restarted)
		z.pass(pub, logging.New("restarted"), h.lapse.UnixMilli())
		if pub.count() != 1 {
			t.Fatalf("the answer to the new request %d published %d settlements, want 1", renewed, pub.count())
		}
	})

	t.Run("two-listener", func(t *testing.T) {
		h := claimThatRunsOut(t)
		b := openVerifyingStore(t, h.conn, h.fake)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, b)
		zb, pubB := testSummarizer(b, 0), &recPub{}
		waitA, _ := waiting(h.z)
		h.fake.Set(h.lapse)
		zb.pass(pubB, logging.New("b"), h.lapse.UnixMilli())
		h.requireTakenAgain(t, zb, b, "the second listener's pass")
		waitB, _ := waiting(zb)

		answer(t, h.writer, h.request, h.s, b)
		now := h.lapse.UnixMilli()
		if _, held, err := h.s.ClaimStillHeld(verifyRecordKey, waitA.generation, waitA.hash, waitA.claimID, waitA.claimedAt, waitA.requested, now, 0); err != nil || held {
			t.Fatalf("the first listener's authorization read, of its claim as it wrote it at %d, after the second listener took the claim over at %d = %v, %v; want refused",
				waitA.claimedAt, waitB.claimedAt, held, err)
		}
		if _, held, err := b.ClaimStillHeld(verifyRecordKey, waitB.generation, waitB.hash, waitB.claimID, waitB.claimedAt, waitB.requested, now, 0); err != nil || !held {
			t.Fatalf("the second listener's authorization read of the claim it took over = %v, %v; want held", held, err)
		}
		h.z.pass(h.pub, logging.New("a"), now)
		zb.pass(pubB, logging.New("b"), now)
		if h.pub.count() != 0 || pubB.count() != 1 {
			t.Fatalf("on the answer to the episode's request %d the first listener published %d settlements and the second %d; want the second alone, once", h.request, h.pub.count(), pubB.count())
		}
	})
}

// A delayed completion belongs to the holder that started it, not a listener that took the same
// generation over. Neither a failed publication's release nor a successful publication's mark
// may change the successor's claim or its episode's one outstanding request.
func TestALateCompletionCannotClearATakenOverClaim(t *testing.T) {
	for _, completion := range []string{"release", "mark"} {
		t.Run(completion, func(t *testing.T) {
			h := claimThatRunsOut(t)
			b := openVerifyingStore(t, h.conn, h.fake)
			waitHeadCached(t, func(st State) bool { return st.Claim != nil }, b)
			zb, pubB := testSummarizer(b, 0), &recPub{}
			h.fake.Set(h.lapse)
			now := h.lapse.UnixMilli()
			zb.pass(pubB, logging.New("b"), now)
			h.requireTakenAgain(t, zb, b, "B's takeover")
			before, beforeRevision := recordRunsStored(t, b)
			if before.Claim.ClaimedAt == h.claimed.Claim.ClaimedAt || before.SettledEmitted || pubB.count() != 0 {
				t.Fatalf("B's takeover left claim %+v, settled %v and %d publications; want a different holder, unsettled and unpublished",
					before.Claim, before.SettledEmitted, pubB.count())
			}

			var changed bool
			var err error
			switch completion {
			case "release":
				changed, err = h.s.ReleaseClaim(verifyRecordKey, h.claimed.Generation, h.claimed.Claim.ID, h.claimed.Claim.ClaimedAt)
			case "mark":
				withoutClaim := h.claimed
				withoutClaim.Claim = nil
				if marked, err := h.s.MarkSettled(verifyRecordKey, withoutClaim); err != nil || marked {
					t.Errorf("a publication with no claim marked B's record: %v, %v; want false, nil", marked, err)
				}
				changed, err = h.s.MarkSettled(verifyRecordKey, h.claimed)
			}
			if err != nil || changed {
				t.Errorf("A's late %s = %v, %v; want false, nil after B took the claim over", completion, changed, err)
			}
			after, afterRevision := recordRunsStored(t, b)
			if afterRevision != beforeRevision || !reflect.DeepEqual(after, before) {
				t.Errorf("A's late %s changed B's record from revision %d to %d: before %+v (claim %+v), after %+v (claim %+v)",
					completion, beforeRevision, afterRevision, before, before.Claim, after, after.Claim)
			}
			if request := storedRequest(t, b); request != h.request {
				t.Errorf("A's late %s changed the outstanding request from %d to %d", completion, h.request, request)
			}

			answer(t, h.writer, h.request, h.s, b)
			h.z.pass(h.pub, logging.New("a"), now)
			zb.pass(pubB, logging.New("b"), now)
			zb.pass(pubB, logging.New("b"), now)
			if h.pub.count() != 0 || pubB.count() != 1 {
				t.Errorf("on the original request %d's answer A published %d settlements and B %d; want B alone, once",
					h.request, h.pub.count(), pubB.count())
			}
			settled, _ := recordRunsStored(t, b)
			if settled.Claim != nil || settled.Generation != before.Generation || !settled.SettledEmitted ||
				settled.EmittedCount != before.EmittedCount+1 || settled.SettledHash != before.Claim.Hash {
				t.Errorf("B's publication left record %+v (claim %+v); want its generation %d settled once with no claim and snapshot %s",
					settled, settled.Claim, before.Generation, before.Claim.Hash)
			}
		})
	}
}

// Reclaiming an unidentified claim moves Generation before a new listener asks again.
// The earlier release's generation-only ownership checks must then refuse the new claim.
// Neither its old answer nor its former holder may publish the head.
func TestAnUnidentifiedClaimFencesItsGenerationOnlyHolder(t *testing.T) {
	h := claimThatRunsOut(t)
	legacy, changed, err := h.s.casState(verifyRecordKey, func(st *State) (bool, error) {
		st.Claim.ID = ""
		return true, nil
	})
	if err != nil || !changed {
		t.Fatalf("write the unidentified claim: changed %v, error %v", changed, err)
	}
	generation, hash := legacy.Generation, legacy.Hash()
	// These are the earlier release's ownership predicates, without its separate answer and
	// liveness checks. They compare neither a claim ID nor a holder timestamp.
	ownsSnapshot := func(st State) bool {
		return st.Claim != nil && st.Claim.Generation == generation &&
			st.Claim.Hash == hash && st.Generation == generation
	}
	ownsClaim := func(st State) bool {
		return st.Claim != nil && st.Claim.Generation == generation
	}
	predicates := []struct {
		name    string
		accepts func(State) bool
	}{
		{"authorize", func(st State) bool { return !st.SettledEmitted && ownsSnapshot(st) && st.Hash() == hash }},
		{"refresh", ownsSnapshot},
		{"give-up", ownsSnapshot},
		{"release", ownsClaim},
		{"mark", ownsClaim},
	}
	for _, predicate := range predicates {
		if !predicate.accepts(legacy) {
			t.Fatalf("the generation-only %s control refused its own unidentified claim", predicate.name)
		}
	}

	h.fake.Set(h.lapse)
	now := h.fake.Now().UnixMilli()
	_, revision := recordRunsStored(t, h.s)
	if _, taken, err := h.s.TakeOverClaim(verifyRecordKey, generation, hash, now-verifyClaimWindow.Milliseconds(), now, 0); err != nil || taken {
		t.Fatalf("direct takeover of an unidentified claim = %v, %v; want false, nil", taken, err)
	}
	if st, after := recordRunsStored(t, h.s); after != revision || !reflect.DeepEqual(st, legacy) {
		t.Fatalf("refused takeover changed revision %d to %d or the legacy claim: %+v", revision, after, st)
	}
	restarted := openVerifyingStore(t, h.conn, h.fake)
	waitHeadCached(t, func(st State) bool { return st.Claim != nil && st.Claim.ID == "" }, restarted)
	z, pub := testSummarizer(restarted, 0), &recPub{}
	z.pass(pub, logging.New("restarted"), now)
	reclaimed, _ := recordRunsStored(t, restarted)
	if reclaimed.Generation <= generation || reclaimed.Claim != nil {
		t.Fatalf("reclaim left generation %d and claim %+v; want a generation past %d and no claim",
			reclaimed.Generation, reclaimed.Claim, generation)
	}
	z.pass(pub, logging.New("restarted"), now)
	request := asked(t, z)
	current, _ := recordRunsStored(t, restarted)
	if current.Claim == nil || current.Claim.ID == "" || current.Claim.Generation != current.Generation ||
		current.Generation <= generation || current.Hash() != hash || request <= h.request {
		t.Fatalf("reclaimed record carries claim %+v at generation %d, hash %s and request %d; want a fresh claim and request after generation %d and request %d on snapshot %s",
			current.Claim, current.Generation, current.Hash(), request, generation, h.request, hash)
	}
	for _, predicate := range predicates {
		if predicate.accepts(current) {
			t.Errorf("the earlier generation-only %s predicate accepts the reclaimed record", predicate.name)
		}
	}

	answer(t, h.writer, h.request, h.s, restarted)
	oldWait, _ := waiting(h.z)
	h.z.authorize(h.pub, logging.New("earlier"), verifyRecordKey, recordRunsSHA, oldWait, now)
	z.pass(pub, logging.New("restarted"), now)
	if h.pub.count() != 0 || pub.count() != 0 || storedRequest(t, restarted) != request {
		t.Fatalf("the old answer published %d earlier and %d current settlements or displaced the fresh request",
			h.pub.count(), pub.count())
	}
	answer(t, h.writer, request, restarted)
	z.pass(pub, logging.New("restarted"), now)
	z.pass(pub, logging.New("restarted"), now)
	settled, _ := recordRunsStored(t, restarted)
	if pub.count() != 1 || !settled.SettledEmitted || settled.Claim != nil || settled.EmittedCount != 1 {
		t.Fatalf("the fresh answer published %d settlements and left record %+v; want one marked settlement and no claim", pub.count(), settled)
	}
}

// A head record that expires or is deleted while its verify request stays in the bucket restarts
// at Generation 0 when a later observation recreates it. A listener claiming that recreated record
// must not reuse the earlier incarnation's request or publish on an answer whose GitHub read began
// before the recreated record existed.
func TestARecreatedRecordMustNotReuseAnEarlierIncarnationsVerifyRequest(t *testing.T) {
	h := claimThatRunsOut(t)
	oldReq := h.request

	if err := h.s.watcher.KV().WatchHandle().Delete(testnats.Context(t), verifyRecordKey); err != nil {
		t.Fatalf("delete the head record: %v", err)
	}

	restarted := openVerifyingStore(t, h.conn, h.fake)
	if err := restarted.Record(context.Background(), recordRunsCheck("ci-new", 99, "completed", "success", "2026-11-22T00:10:00Z")); err != nil {
		t.Fatalf("recreate the head record: %v", err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks["ci-new"].CheckRunID == 99 && st.Claim == nil }, restarted)

	z, pub := testSummarizer(restarted, 0), &recPub{}
	now := h.fake.Now().UnixMilli()
	z.pass(pub, logging.New("restarted"), now)
	wait, held := waiting(z)
	if !held {
		t.Fatal("the listener did not claim the recreated record")
	}
	if wait.requested <= oldReq {
		t.Errorf("the recreated record reused the earlier incarnation's verify request %d (got requested=%d); want a request past %d", oldReq, wait.requested, oldReq)
	}

	// Dispatch answers the earlier incarnation's request, whose GitHub read began before the
	// recreated record existed: it must authorize nothing.
	answer(t, h.writer, oldReq, restarted)
	z.pass(pub, logging.New("restarted"), now)
	if pub.count() != 0 {
		t.Errorf("the answer to the earlier incarnation's request %d published %d settlements for the recreated record, want 0", oldReq, pub.count())
	}

	if wait.requested > oldReq {
		answer(t, h.writer, wait.requested, restarted)
		z.pass(pub, logging.New("restarted"), now)
		if pub.count() != 1 {
			t.Errorf("the answer to the recreated record's own request %d published %d settlements, want 1", wait.requested, pub.count())
		}
	}
}

// Two incarnations can have the same generation, snapshot and holder timestamp. The earlier
// holder must not publish or mutate the later claim, even when an older writer drops its ID.
// Its late wait cleanup must also leave the new wait and request in place. Only the new claim's
// own answer may publish the head.
func TestAnEarlierIncarnationCannotPublishOrChangeTheCurrentClaim(t *testing.T) {
	for _, droppedID := range []bool{false, true} {
		name := "another ID"
		if droppedID {
			name = "dropped ID"
		}
		t.Run(name, func(t *testing.T) {
			h := claimThatRunsOut(t)
			oldWait, _ := waiting(h.z)
			// Hold the earlier holder's cached claim while its record is deleted and recreated.
			h.s.StopWatch()
			if err := h.s.watcher.KV().WatchHandle().Delete(testnats.Context(t), verifyRecordKey); err != nil {
				t.Fatalf("delete the earlier incarnation: %v", err)
			}
			b := openVerifyingStore(t, h.conn, h.fake)
			readyHead(t, b)
			waitHeadCached(t, func(st State) bool { return st.Claim == nil }, b)
			zb, pubB := testSummarizer(b, 0), &recPub{}
			now := h.fake.Now().UnixMilli()
			zb.pass(pubB, logging.New("b"), now)
			newWait, held := waiting(zb)
			claimed, _ := recordRunsStored(t, b)
			if !held || claimed.Claim == nil || claimed.Claim.ID == "" || claimed.Claim.ID == h.claimed.Claim.ID ||
				claimed.Generation != h.claimed.Generation || claimed.Hash() != h.claimed.Hash() ||
				claimed.Claim.ClaimedAt != h.claimed.Claim.ClaimedAt || newWait.requested <= h.request {
				t.Fatalf("the recreated record carries claim %+v and wait %+v (held %v); want only its ID and request to differ from %+v and request %d",
					claimed.Claim, newWait, held, h.claimed.Claim, h.request)
			}
			if droppedID {
				if _, changed, err := b.casState(verifyRecordKey, func(st *State) (bool, error) {
					st.Claim.ID = ""
					return true, nil
				}); err != nil || !changed {
					t.Fatalf("drop the current claim's ID: changed %v, error %v", changed, err)
				}
				waitHeadCached(t, func(st State) bool { return st.Claim != nil && st.Claim.ID == "" }, b)
			}
			// The earlier answer reaches the earlier request but not the current claim's request.
			answer(t, h.writer, h.request, b)
			before, beforeRevision := recordRunsStored(t, b)
			logger := logging.New("earlier")
			if h.z.authorize(h.pub, logger, verifyRecordKey, recordRunsSHA, oldWait, now) || h.pub.count() != 0 {
				t.Fatalf("the earlier holder published on a different incarnation's claim: %d settlements", h.pub.count())
			}
			if _, refreshed, err := h.s.refreshClaim(verifyRecordKey, oldWait.generation, oldWait.hash, oldWait.claimID, oldWait.claimedAt); err != nil || refreshed {
				t.Fatalf("the earlier holder refreshed the current claim: %v, %v", refreshed, err)
			}
			if released, err := h.s.ReleaseClaim(verifyRecordKey, oldWait.generation, oldWait.claimID, oldWait.claimedAt); err != nil || released {
				t.Fatalf("the earlier holder released the current claim: %v, %v", released, err)
			}
			if marked, err := h.s.MarkSettled(verifyRecordKey, h.claimed); err != nil || marked {
				t.Fatalf("the earlier holder marked the current claim: %v, %v", marked, err)
			}
			cached, ok := h.s.cached(verifyRecordKey)
			if !ok {
				t.Fatal("the stopped watcher lost the earlier holder's cached claim")
			}
			h.z.giveUp(logger, verifyRecordKey, cached, oldWait, now, "the earlier request was abandoned")
			after, afterRevision := recordRunsStored(t, b)
			if afterRevision != beforeRevision || !reflect.DeepEqual(after, before) {
				t.Fatalf("the earlier holder changed the current record from revision %d to %d: before %+v, after %+v",
					beforeRevision, afterRevision, before, after)
			}
			// A late look at the old wait must neither act on the cached new claim nor forget
			// the new incarnation's local wait when it drops the old one.
			zb.checkVerify(pubB, logging.New("b"), verifyRecordKey, oldWait, now)
			if current, ok := waiting(zb); !ok || current != newWait || storedRequest(t, b) != newWait.requested || pubB.count() != 0 {
				t.Fatalf("the earlier wait displaced the current wait or request: wait %+v (held %v), want %+v; published %d",
					current, ok, newWait, pubB.count())
			}
			if droppedID {
				// An unidentified claim cannot use either existing wait. Once it lapses, the
				// listener takes it over with a fresh ID and writes its own request.
				h.fake.Set(h.lapse)
				now = h.lapse.UnixMilli()
				zb.pass(pubB, logging.New("b"), now)
				zb.pass(pubB, logging.New("b"), now)
				current, ok := waiting(zb)
				if !ok || current.claimID == "" || current.claimID == newWait.claimID || current.requested <= newWait.requested {
					t.Fatalf("the unidentified claim did not ask under a fresh ID: %+v (held %v), earlier %+v", current, ok, newWait)
				}
				newWait = current
			}

			answer(t, h.writer, newWait.requested, b)
			zb.pass(pubB, logging.New("b"), now)
			if h.pub.count() != 0 || pubB.count() != 1 {
				t.Fatalf("the current request %d's answer published %d settlements from the earlier holder and %d from the current holder; want the current holder alone, once",
					newWait.requested, h.pub.count(), pubB.count())
			}
			settled, _ := recordRunsStored(t, b)
			if !settled.SettledEmitted || settled.Claim != nil || settled.EmittedCount != before.EmittedCount+1 {
				t.Fatalf("the current holder's publication left record %+v; want one marked settlement and no claim", settled)
			}
		})
	}
}

// A request whose Put succeeded but whose reply was lost is found by its own claim ID and
// generation, without another write. Its answer still publishes under that live claim.
func TestARequestWhoseReplyWasLostIsAdoptedByItsClaim(t *testing.T) {
	h := claimThatRunsOut(t)
	wait, _ := waiting(h.z)
	wait.requested = 0
	now := h.fake.Now().UnixMilli()
	h.z.ask(logging.New("test"), verifyRecordKey, verifyHead, now, wait)
	if requested, stored := asked(t, h.z), storedRequest(t, h.s); requested != h.request || stored != h.request {
		t.Fatalf("recovery waits at %d and stores request %d, want the original request %d without another write", requested, stored, h.request)
	}
	answer(t, h.writer, h.request, h.s)
	h.z.pass(h.pub, logging.New("test"), now)
	if h.pub.count() != 1 {
		t.Fatalf("the recovered request %d's answer published %d settlements, want 1", h.request, h.pub.count())
	}
}
