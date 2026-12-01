package requests

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answeredBeforeWaiting waits until a backend waits on a lock behind holder's backend
// (storetest.LockWaitersBehind), or until the LogJudged call whose answer comes on answered
// (onItsOwn) answers, whichever comes first, and answers that call's answer when it came first:
// the call then never waited on holder's lock, which the caller fails. what names holder in the
// wait's failure.
func answeredBeforeWaiting(t *testing.T, m *Machine, what string, holder uint32, answered <-chan callAnswer[JudgedLog]) *callAnswer[JudgedLog] {
	t.Helper()
	var early *callAnswer[JudgedLog]
	testwait.Until(t, fmt.Sprintf("LogJudged to wait on a lock behind %s (backend %d), or its answer", what, holder), func() ([]int32, bool) {
		select {
		case got := <-answered:
			early = &got
			return nil, true
		default:
		}
		waiting := storetest.LockWaitersBehind(t, m.Store.Pool, holder)
		return waiting, len(waiting) > 0
	})
	return early
}

// TestLogJudgedWaitsForAnApprovalStillCommitting: the judge writes its verdict's row on its own when
// its approval answered an error, and that error can come while the approval's transaction is
// still committing: its request.judged row is written and not yet visible. LogJudged takes the
// request's row for share before it reads whether the approval's own row is there, which waits for
// that COMMIT or its abort and then reads what settled: LogJudged's backend waits on a lock behind
// the held approval's, and an approval that commits then leaves its one row and LogJudged writes
// nothing. The wait is bounded by lock_timeout at half of what is left of LogJudged's run
// (landedWait): an approval that holds past it gets a row saying applied "unknown", never false.
// That row's run is on a clocktest.Fake the test never moves, so the server's lock_timeout alone
// ends the wait. testHoldCommit holds the approval with every row written.
func TestLogJudgedWaitsForAnApprovalStillCommitting(t *testing.T) {
	t.Parallel()
	const reason = "INFRA-12: rotate the deploy key"
	failureRow := map[string]any{"verdict": "approve", "applied": AppliedUnknown, "not_applied": "the decision's COMMIT failed: unexpected EOF"}
	// hold runs the judge's approval of recordID in the background, held uncommitted with its
	// rows written, and answers once it is held, with the backend that holds its transaction;
	// release ends the hold with err, nil to commit.
	hold := func(t *testing.T, m *Machine, recordID string) (release func(error), approved <-chan error, backend uint32) {
		t.Helper()
		held, releases, done := make(chan uint32, 1), make(chan error), make(chan error, 1)
		var once sync.Once
		m.testHoldCommit = func(backend uint32) error {
			once.Do(func() { held <- backend })
			return <-releases
		}
		go func() {
			_, err := m.ApplyJudgeDecision(context.Background(), recordID, judgeModel, map[string]any{"verdict": "approve"})
			done <- err
		}()
		select {
		case backend = <-held:
		case err := <-done:
			t.Fatalf("the judge's approval ended before its COMMIT was held: %v", err)
		}
		return func(err error) { releases <- err }, done, backend
	}

	t.Run("the approval commits while LogJudged waits", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		release, approved, approval := hold(t, m, *req.RecordID)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		answered := onItsOwn(func() (JudgedLog, error) {
			return m.LogJudged(ctx, *req.RecordID, judgeModel, failureRow)
		})
		if early := answeredBeforeWaiting(t, m, "the held approval", approval, answered); early != nil {
			// LogJudged did not wait: let the approval commit, and count what the trail holds.
			release(nil)
			<-approved
			judged := readJudged(t, m, *req.RecordID)
			t.Fatalf("LogJudged = %q, %v while the approval's COMMIT was in flight, and the trail holds %d request.judged rows %+v; want it to wait for the COMMIT and write nothing", early.value.Write, early.err, len(judged), judged)
		}
		release(nil)
		if err := <-approved; err != nil {
			t.Fatalf("the held approval, released: %v", err)
		}
		got := testwait.Receive(t, "LogJudged's answer once the approval committed", answered)
		if got.err != nil || got.value.Write != JudgedAlreadyApplied {
			t.Fatalf("LogJudged after the COMMIT = %q, %v; want %q and nothing written", got.value.Write, got.err, JudgedAlreadyApplied)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].applied != "true" {
			t.Errorf("request.judged rows = %+v; want the approval's own row alone, applied true", judged)
		}
	})

	t.Run("the approval holds past LogJudged's deadline", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		start := time.Now()
		fake := clocktest.New(start)
		m.Clock = fake
		// The run ends on the fake, which never reaches its end, from a parent that reports no
		// deadline (t.Context()), since a fake's context reports its parent's.
		const run = 200 * time.Millisecond
		runCtx, cancel := fake.WithTimeout(t.Context(), run)
		defer cancel()
		ctx := withJudgeRunEnd(runCtx, start.Add(run))
		if wait := m.landedWait(ctx); wait != run/2 {
			t.Fatalf("landedWait with %s of the run left = %s; want half of it, %s, so the other half is left to write the row", run, wait, run/2)
		}
		release, approved, _ := hold(t, m, *req.RecordID)
		got := testwait.Receive(t, "LogJudged's answer once the server's lock_timeout ended its wait", onItsOwn(func() (JudgedLog, error) {
			return m.LogJudged(ctx, *req.RecordID, judgeModel, failureRow)
		}))
		release(errors.New("the test aborts the held approval"))
		<-approved
		if got.err != nil || got.value.Write != JudgedAppliedUnknown {
			t.Fatalf("LogJudged while the approval held past its deadline = %q, %v; want %q", got.value.Write, got.err, JudgedAppliedUnknown)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].applied != AppliedUnknown {
			t.Errorf("request.judged rows = %+v; want LogJudged's alone, applied %q, never false", judged, AppliedUnknown)
		}
	})
}

// TestLogJudgedRecordsACancelCommittingUnderIt: the row LogJudged writes says what became of the
// request as the request's own row says it once every write already holding that row has ended.
// A session's cancel takes the request's row for update; LogJudged takes it for share, so a cancel
// still committing when the judge writes its row is waited for: LogJudged's backend waits on a lock
// behind the cancel's, and the row and its verdict say not pending rather than handed to the
// person. The cancel is held here, written and uncommitted.
func TestLogJudgedRecordsACancelCommittingUnderIt(t *testing.T) {
	t.Parallel()
	m, enr, key := newJudgeFixture(t)
	req := pendingJudgeable(t, m, enr, key, "ACME-12: rotate the deploy key", 600, "DEEL_API_KEY")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select 1 from requests where id=$1 for update`, req.ID); err != nil {
		t.Fatal(err)
	}
	actor := "session:" + enr
	end := store.RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: "cancelled by the requesting session"}
	if _, err := store.EndPendingRequests(ctx, tx, store.RequestByID, req.ID, end); err != nil {
		t.Fatal(err)
	}
	answered := onItsOwn(func() (JudgedLog, error) {
		return m.LogJudged(ctx, *req.RecordID, judgeModel, map[string]any{"error": "the model did not answer"})
	})
	if early := answeredBeforeWaiting(t, m, "the held cancel", tx.Conn().PgConn().PID(), answered); early != nil {
		t.Fatalf("LogJudged = %+v, %v while the cancel was still committing; want it to wait for the cancel and record it", early.value, early.err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("the held cancel: %v", err)
	}
	got := testwait.Receive(t, "LogJudged's answer once the cancel committed", answered)
	if got.err != nil || got.value.Verdict != JudgedNotPending {
		t.Fatalf("LogJudged after the cancel committed = %+v, %v; want verdict %q", got.value, got.err, JudgedNotPending)
	}
	if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].verdict != JudgedNotPending {
		t.Errorf("request.judged rows = %+v; want one, verdict %q", judged, JudgedNotPending)
	}
}
