//go:build testhooks

package cistore

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

func TestARetriedAnswerKeepsTheRevisionItReadFirst(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn)
	writerClock, steps, start := onBackoffFake(writer.store)
	readyHead(t, s)
	z, pub := testSummarizer(s, 0), &recPub{}
	z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
	read := asked(t, z)

	var once sync.Once
	attempts := 0
	var dropped bool
	var rewritten error
	writer.store.testHooks.casHook = func(string) {
		attempts++
		once.Do(func() {
			fake.Advance(verifyTimeout)
			z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
			wait, held := waiting(z)
			if !held {
				dropped = true
				return
			}
			_, rewritten = s.requestVerify(t.Context(), verifyHead, wait.generation, wait.claimID)
		})
	}
	stream := streamOf(t, writer)
	var marked error
	drive(t, writerClock, steps, start, func() {
		_, marked = writer.MarkVerified(context.Background(), verifyHead, read, stream)
	})
	if dropped {
		t.Fatal("the claim refresh dropped the verify wait")
	}
	if rewritten != nil {
		t.Fatalf("rewrite the request under the same claim: %v", rewritten)
	}
	if marked != nil {
		t.Fatalf("mark verified: %v", marked)
	}
	writer.store.testHooks.casHook = nil
	if attempts < 2 {
		t.Fatalf("the answer was written in %d attempts; the test needs its first to lose", attempts)
	}
	if again, stored := asked(t, z), storedRequest(t, s); again != read || stored <= read {
		t.Fatalf("after the interleaved rewrite the listener waits at %d and the bucket's request is at %d, want the original wait at %d and a newer stored request", again, stored, read)
	}
	st, _ := recordRunsStored(t, s)
	if st.VerifiedRev != read {
		t.Fatalf("the retried answer wrote VerifiedRev %d, want the revision read, %d", st.VerifiedRev, read)
	}

	later := fake.Now().UnixMilli()
	waitHeadCached(t, func(st State) bool { return st.VerifiedRev == read && st.Claim != nil }, s)
	z.pass(t.Context(), pub, logging.New("test"), later)
	if pub.count() != 1 {
		t.Fatalf("the retried answer, at the claim's request %d, published %d settlements after the request's timeout, want 1", read, pub.count())
	}
}

func TestRecordRunsAppliesEveryRuleAgainAfterLosingItsCompareAndSwap(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	ctx := context.Background()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	writerClock, steps, start := onBackoffFake(writer.store)
	if _, err := s.Record(ctx, recordRunsCheck("ci-ok", 5, "completed", "failure", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("record: %v", err)
	}
	attempts := 0
	writer.store.testHooks.casHook = func(string) {
		attempts++
		if attempts == 1 {
			if _, err := s.Record(ctx, recordRunsCheck("ci-ok", 9, "completed", "success", "2026-11-22T00:09:00Z")); err != nil {
				t.Errorf("the write that lands between the batch's read and its write: %v", err)
			}
		}
	}
	var err error
	drive(t, writerClock, steps, start, func() {
		_, err = writer.RecordRuns(ctx, []contracts.CIObservation{
			recordRunsCheck("ci-ok", 7, "queued", "", "2026-11-22T00:07:00Z"),
			recordRunsCheck("lint", 11, "completed", "success", "2026-11-22T00:07:30Z"),
		})
	})
	writer.store.testHooks.casHook = nil
	if err != nil || attempts < 2 {
		t.Fatalf("RecordRuns = %v in %d attempts; want it written after losing its first compare-and-swap", err, attempts)
	}
	st, _ := recordRunsStored(t, s)
	if got := st.Checks["ci-ok"]; got.CheckRunID != 9 || got.Status != "completed" {
		t.Fatalf("ci-ok is %+v, want run 9 completed: the retried batch's older run replaced the newer one", got)
	}
	if got := st.Checks["lint"]; got.CheckRunID != 11 {
		t.Fatalf("lint is %+v, want run 11: the retried batch lost a run", got)
	}
}
