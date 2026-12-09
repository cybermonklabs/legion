package requests

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func outcomeWait(t *testing.T, m *Machine, holder uint32, answered <-chan callAnswer[KeyDecisionState]) *callAnswer[KeyDecisionState] {
	t.Helper()
	var early *callAnswer[KeyDecisionState]
	testwait.Until(t, fmt.Sprintf("the keyed outcome read to wait behind backend %d", holder), func() ([]int32, bool) {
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

func TestReadJudgeKeyOutcomeWaitsForAResultStillCommitting(t *testing.T) {
	t.Parallel()
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("abort-%v", abort), func(t *testing.T) {
			m, enr, key := newScopedFixture(t)
			r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
			claim := keyClaim(t, m, r, "DEEL_API_KEY")
			held, release, done := make(chan uint32, 1), make(chan error, 1), make(chan error, 1)
			m.testHoldCommit = func(pid uint32) error { held <- pid; return <-release }
			go func() {
				_, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"})
				done <- err
			}()
			pid := testwait.Receive(t, "the completed result before COMMIT", held)
			defer func() {
				select {
				case release <- errors.New("test finished"):
				default:
				}
			}()
			if abort {
				fake, ctx := judgeRun(t, 200*time.Millisecond)
				m.Clock = fake
				if m.landedWait(ctx) != 100*time.Millisecond {
					t.Fatal("outcome lock wait did not retain half the run")
				}
				got := testwait.Receive(t, "the outcome lock timeout", onItsOwn(func() (KeyDecisionState, error) { return m.ReadJudgeKeyOutcome(ctx, claim) }))
				release <- errors.New("abort held result")
				if err := testwait.Receive(t, "the aborted result", done); err == nil {
					t.Fatal("held result committed")
				}
				if got.err == nil || got.value.Result != "" {
					t.Fatalf("an unread outcome invented state: %+v,%v", got.value, got.err)
				}
				if rows := readJudged(t, m, *r.RecordID); len(rows) != 0 {
					t.Fatalf("aborted result wrote audit: %+v", rows)
				}
				return
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			answered := onItsOwn(func() (KeyDecisionState, error) { return m.ReadJudgeKeyOutcome(ctx, claim) })
			if early := outcomeWait(t, m, pid, answered); early != nil {
				release <- nil
				<-done
				t.Fatalf("outcome returned before COMMIT: %+v,%v", early.value, early.err)
			}
			release <- nil
			if err := testwait.Receive(t, "the committed result", done); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the committed keyed outcome", answered)
			if got.err != nil || got.value.Result != "granted" || got.value.RecordID == "" {
				t.Fatalf("outcome = %+v,%v", got.value, got.err)
			}
			if rows := readJudged(t, m, *r.RecordID); len(rows) != 1 || rows[0].applied != "true" {
				t.Fatalf("duplicate or missing audit: %+v", rows)
			}
		})
	}
}

func TestReadJudgeKeyOutcomeWaitsForACancelCommittingUnderIt(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	r := scopedPending(t, m, enr, key, "DEEL_API_KEY")
	claim := keyClaim(t, m, r, "DEEL_API_KEY")
	tx, err := m.Store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	actor := "session:" + enr
	if _, err := endPendingRequests(t.Context(), tx, requestByID, r.ID, requestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: "cancelled by the requesting session"}); err != nil {
		t.Fatal(err)
	}
	answered := onItsOwn(func() (KeyDecisionState, error) { return m.ReadJudgeKeyOutcome(t.Context(), claim) })
	if early := outcomeWait(t, m, tx.Conn().PgConn().PID(), answered); early != nil {
		t.Fatalf("outcome bypassed cancel: %+v,%v", early.value, early.err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the outcome after cancellation committed", answered)
	if got.err != nil || got.value.Result != "pending" || got.value.Verdict != "" {
		t.Fatalf("cancelled outcome = %+v,%v", got.value, got.err)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "settled", false); !errors.Is(err, ErrTerminal) {
		t.Fatalf("terminal notice = %v", err)
	}
	if rows := readJudged(t, m, *r.RecordID); len(rows) != 0 {
		t.Fatalf("cancel invented a model result: %+v", rows)
	}
}
