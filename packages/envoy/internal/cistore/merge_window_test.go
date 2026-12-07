package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// windowApp is the merge window's App in the rows below, the one their listener's store and
// Dispatch's writer are given (WithMergeWindowApp, WithWriterMergeWindowApp), and foreignApp
// another App, which posts a run of the same name.
const (
	windowApp  = "5341305"
	foreignApp = "5341306"
)

// windowRun is a finished run of recordRunsHead named merge-window, posted by app.
func windowRun(id uint64, conclusion, observedAt, app string) contracts.CIObservation {
	run := recordRunsCheck("merge-window", id, "completed", conclusion, observedAt)
	run.AppID = app
	return run
}

// windowHead is a head whose runs have concluded -- ciOK and the merge window's failed run 2 --
// recorded through a listener's store with ENVOY_CI_VERIFY on, whose summary loop has claimed it
// and written the claim's one verify request, and Dispatch's writer of the same bucket. Both are
// given windowApp as the merge window's App. The store stamps on fake, and each pass runs at a
// moment of it (verifyFake).
type windowHead struct {
	s       *Store
	writer  *Writer
	z       *summarizer
	pub     *recPub
	fake    *clocktest.Fake
	ciOK    contracts.CIObservation
	window  contracts.CIObservation
	claimed State
	request uint64
}

// claimWindowHead records the head's two runs and has the summary loop claim the head and write
// the claim's one verify request.
func claimWindowHead(t *testing.T) *windowHead {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := verifyFake()
	h := &windowHead{
		s:      openStore(t, conn, WithTTL(time.Hour), WithVerify(true), WithClock(stampsOn(fake)), WithMergeWindowApp(windowApp)),
		writer: dispatchWriter(t, conn, WithWriterMergeWindowApp(windowApp)),
		pub:    &recPub{},
		fake:   fake,
		ciOK:   recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"),
		window: windowRun(2, "failure", "2026-11-22T00:06:00Z", windowApp),
	}
	for _, run := range []contracts.CIObservation{h.ciOK, h.window} {
		if err := h.s.Record(context.Background(), run); err != nil {
			t.Fatalf("record %s: %v", run.CheckName, err)
		}
	}
	waitCacheChecks(t, h.s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
	h.z = testSummarizer(h.s, 0)
	h.pass()
	h.request = asked(t, h.z)
	h.claimed, _ = recordRunsStored(t, h.s)
	if h.claimed.Claim == nil || h.claimed.Claim.Generation != h.claimed.Generation {
		t.Fatalf("the first pass left the record %+v, want a claim of its generation", h.claimed)
	}
	if h.pub.count() != 0 {
		t.Fatalf("published %d settlements before any answer", h.pub.count())
	}
	return h
}

// pass runs one summary pass at the fake's moment.
func (h *windowHead) pass() {
	h.z.pass(h.pub, logging.New("test"), h.fake.Now().UnixMilli())
}

// observe records run through the listener's store, as its webhook does, and waits until the
// store's cache holds the record with it.
func (h *windowHead) observe(t *testing.T, run contracts.CIObservation) {
	t.Helper()
	if err := h.s.Record(context.Background(), run); err != nil {
		t.Fatalf("record %s run %d: %v", run.CheckName, run.CheckRunID, err)
	}
	waitHeadCached(t, func(st State) bool { return uint64(st.Checks[run.CheckName].CheckRunID) == run.CheckRunID }, h.s)
}

// answer is Dispatch's answer to request: it writes the runs it read of the head from GitHub
// (Writer.RecordRuns) and then the request's revision as the record's VerifiedRev, and waits until
// the store's cache holds the answer. It fails t where the runs changed the record, which here
// holds every run GitHub has.
func (h *windowHead) answer(t *testing.T, request uint64, runs ...contracts.CIObservation) {
	t.Helper()
	changed, err := h.writer.RecordRuns(context.Background(), runs)
	if err != nil {
		t.Fatalf("write Dispatch's read of the head: %v", err)
	}
	if changed {
		stored, _ := recordRunsStored(t, h.s)
		t.Fatalf("Dispatch's read of the runs the record holds changed it: %+v", stored.Checks)
	}
	answer(t, h.writer, request, h.s)
}

// settlement is the summary of the settlement pub published last.
func (h *windowHead) settlement(t *testing.T) Summary {
	t.Helper()
	var sum Summary
	if err := json.Unmarshal([]byte(h.pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	return sum
}

// requestHeld reports whether the bucket holds a verify request of recordRunsHead, and its
// revision, read through the bucket's jetstream handle under the test's context.
func requestHeld(t *testing.T, s *Store) (uint64, bool) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKeyPrefix+"."+verifyRecordKey)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the head's verify request: %v", err)
	}
	return entry.Revision(), true
}

// The merge window posts a `merge-window` check run on a head whenever its verdict on the head
// changes, and the run its App posts is written into the head's record as the window's own. A
// head waiting on its claim's one verify request keeps the claim and the request when such a run
// lands (pending): no pass at a later verifyTimeout writes a request again, and Dispatch's answer
// to the first request publishes one settlement, naming the window's newest run. Any other run
// takes the claim away, so the answer to the old request publishes nothing: a CI run of another
// name (CI-run), and a run named merge-window from another App (foreign-App), which the name alone
// does not make the window's. On a head already settled, the window's new run settles it again,
// naming the run, with no new verify request (settled): the CI runs the earlier answer verified
// have not changed.
func TestAMergeWindowRunLeavesTheClaimInPlace(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		h := claimWindowHead(t)
		newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
		h.observe(t, newer)
		if st, _ := recordRunsStored(t, h.s); st.Claim == nil || st.Claim.Generation != h.claimed.Generation || st.Generation != h.claimed.Generation || st.Hash() != h.claimed.Hash() {
			t.Fatalf("after the window's run the record holds generation %d, claim %+v and snapshot %s; want the claim of generation %d and its snapshot %s",
				st.Generation, st.Claim, st.Hash(), h.claimed.Generation, h.claimed.Hash())
		}
		for timeouts := 1; timeouts <= 2; timeouts++ {
			h.fake.Advance(verifyTimeout)
			h.pass()
			wait, held := waiting(h.z)
			stored, inBucket := requestHeld(t, h.s)
			if !held || wait.generation != h.claimed.Generation || wait.requested != h.request || !inBucket || stored != h.request {
				t.Fatalf("%v after the claim's request the loop holds wait %+v (held %v) and the bucket the request at %d (held %v); want the claim of generation %d and its one request at %d",
					time.Duration(timeouts)*verifyTimeout, wait, held, stored, inBucket, h.claimed.Generation, h.request)
			}
			if h.pub.count() != 0 {
				t.Fatalf("published %d settlements at verifyTimeout %d, before any answer", h.pub.count(), timeouts)
			}
		}

		h.answer(t, h.request, h.ciOK, newer)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("Dispatch's answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
		sum := h.settlement(t)
		if want := []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success"}}; !slices.Equal(sum.CheckRuns, want) {
			t.Fatalf("the settlement names the check runs %+v, want %+v: the window's newest run", sum.CheckRuns, want)
		}
		if sum.Failed.Count != 0 {
			t.Fatalf("the settlement's failed group is %+v, want none: the window's newest run succeeded", sum.Failed)
		}
	})

	t.Run("CI-run", func(t *testing.T) {
		h := claimWindowHead(t)
		lint := recordRunsCheck("lint", 3, "completed", "success", "2026-11-22T00:08:00Z")
		h.observe(t, lint)
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation {
			t.Fatalf("after the lint run the record holds generation %d, the claim's: the run left the claim in place", st.Generation)
		}

		h.answer(t, h.request, h.ciOK, h.window, lint)
		h.pass()
		h.pass()
		if h.pub.count() != 0 {
			t.Fatalf("the answer to the request %d of a claim the lint run took away published %d settlements", h.request, h.pub.count())
		}
		if renewed := asked(t, h.z); renewed <= h.request {
			t.Fatalf("the record's next claim asked at %d, not past the old request at %d", renewed, h.request)
		}
	})

	t.Run("settled", func(t *testing.T) {
		h := claimWindowHead(t)
		h.answer(t, h.request, h.ciOK, h.window)
		h.pass()
		if h.pub.count() != 1 {
			t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", h.request, h.pub.count())
		}
		first := h.settlement(t)
		if first.Failed.Count != 1 || !slices.Equal(first.Failed.Checks, []string{"merge-window"}) {
			t.Fatalf("the first settlement's failed group is %+v, want the window's failed run", first.Failed)
		}
		if revision, held := requestHeld(t, h.s); held {
			t.Fatalf("the bucket still holds a verify request at %d after the head settled", revision)
		}

		newer := windowRun(3, "success", "2026-11-22T00:08:00Z", windowApp)
		h.observe(t, newer)
		h.pass()
		if h.pub.count() != 2 {
			t.Fatalf("the window's new run on the settled head published %d settlements in all, want 2", h.pub.count())
		}
		again := h.settlement(t)
		if want := []CheckRunRef{{Name: "ci-ok", ID: 1, Conclusion: "success"}, {Name: "merge-window", ID: 3, Conclusion: "success"}}; !slices.Equal(again.CheckRuns, want) {
			t.Fatalf("the second settlement names the check runs %+v, want %+v: the window's new run", again.CheckRuns, want)
		}
		if again.Failed.Count != 0 || again.Generation <= first.Generation {
			t.Fatalf("the second settlement is of generation %d with failed group %+v; want a generation past the first's %d and none failed", again.Generation, again.Failed, first.Generation)
		}
		if revision, held := requestHeld(t, h.s); held {
			t.Fatalf("the second settlement wrote a verify request at %d, want none", revision)
		}
		if wait, held := waiting(h.z); held {
			t.Fatalf("the loop waits on a verify request at %d after the second settlement, want no wait", wait.requested)
		}
	})

	t.Run("foreign-App", func(t *testing.T) {
		h := claimWindowHead(t)
		foreign := windowRun(3, "success", "2026-11-22T00:08:00Z", foreignApp)
		h.observe(t, foreign)
		if st, _ := recordRunsStored(t, h.s); st.Generation == h.claimed.Generation || st.Checks["merge-window"].MergeWindow {
			t.Fatalf("after App %s's merge-window run the record holds generation %d (the claim's %d) and the run %+v; want the claim taken away and the run not the window's",
				foreignApp, st.Generation, h.claimed.Generation, st.Checks["merge-window"])
		}

		h.answer(t, h.request, h.ciOK, foreign)
		h.pass()
		h.pass()
		if h.pub.count() != 0 {
			t.Fatalf("the answer to the request %d of a claim App %s's merge-window run took away published %d settlements", h.request, foreignApp, h.pub.count())
		}
	})
}

// A record written before the record kept each run's App holds the head's run with none. Dispatch's
// read of the head, answering the claim's request, writes the same run back naming its App: the
// record keeps the App, and the claim, its generation and its one request stay, so the answer
// publishes the head.
func TestARunNamingItsAppAgainLeavesTheClaimInPlace(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	z.pass(pub, logging.New("test"), fake.Now().UnixMilli())
	request := asked(t, z)
	claimed, _ := recordRunsStored(t, s)

	read := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
	read.AppID = "15368"
	if changed, err := writer.RecordRuns(context.Background(), []contracts.CIObservation{read}); err != nil || !changed {
		t.Fatalf("Dispatch's read naming the run's App = changed %v, %v; want the App written", changed, err)
	}
	if st, _ := recordRunsStored(t, s); st.Checks["ci-ok"].AppID != read.AppID || st.Generation != claimed.Generation || st.Claim == nil || st.Claim.Generation != claimed.Generation {
		t.Fatalf("after the read the record holds generation %d, claim %+v and run %+v; want the claim of generation %d and the run's App %s",
			st.Generation, st.Claim, st.Checks["ci-ok"], claimed.Generation, read.AppID)
	}
	answer(t, writer, request, s)
	z.pass(pub, logging.New("test"), fake.Now().UnixMilli())
	if pub.count() != 1 {
		t.Fatalf("the answer to the claim's request %d published %d settlements, want 1", request, pub.count())
	}
}
