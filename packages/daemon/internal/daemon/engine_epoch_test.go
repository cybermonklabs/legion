package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEngineStopRetiresOnlyWorkFromTheOldRun(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := time.Now().UTC()
	const issue = "TEST-215"
	const oldID = "00000000-0000-4000-8000-000000000002"
	const newID = "00000000-0000-4000-8000-000000000003"
	const requestID = "00000000-0000-4000-8000-000000000004"
	const waitID = "00000000-0000-4000-8000-000000000005"
	oldClaim := supervise.Claim{Token: "legion-test-test-215-implementer", Role: claim.RoleImplementer, Issue: issue, Session: "old-session", Generation: 7}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, f := range []struct {
			id, token, session string
			epoch              int64
		}{
			{oldID, string(oldClaim.Token), oldClaim.Session, 2},
			{newID, "legion-test-test-215-tester", "new-session", 3},
		} {
			if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: f.id, Issue: issue, Claim: f.token,
				Role: "implementer", RunEpoch: f.epoch, ModeEpoch: 1, Revision: 10, IntentAt: now}); err != nil {
				return err
			}
			if _, _, err := record.StartSessionAttempt(ctx, tx, f.id, 7, f.session); err != nil {
				return err
			}
		}
		if _, err := record.QueueEngineRequest(ctx, tx, w.records, record.EngineRequest{ID: requestID, Issue: issue,
			Kind: "session_fact", RunEpoch: 2, ModeEpoch: 1, ExpectedRevision: 10, Body: []byte(`{}`)}, now); err != nil {
			return err
		}
		if _, running, err := record.RunSessionAttempt(ctx, tx, oldID, oldClaim.Generation, oldClaim.Session, now); err != nil || !running {
			return fmt.Errorf("seed old running attempt: running %t, error %v", running, err)
		}
		_, accepted, err := record.RegisterEngineWait(ctx, tx, record.EngineWait{
			ID: waitID, AttemptID: oldID, Issue: issue, RunEpoch: 2, ModeEpoch: 1, SessionID: oldClaim.Session,
			WaitingOn: "person", EndsOn: []record.WaitPredicate{{Type: "ask.answered", ID: "old-ask"}},
			Deadline: now.Add(time.Hour), DeclaredAt: now,
		})
		if err == nil && !accepted {
			return errors.New("fixture did not register the old wait")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cursor := int64(9)
	status := func(seq, epoch int64, before, after string) error {
		wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"issue.status_changed","issue_key":%q,"project":"TEST","revision":%d,"run_epoch":%d,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":%q,"new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":2}}`, seq, seq, issue, seq+1, epoch, before, after)
		return w.consumeEngineDelivery(ctx, &cursor, "notifications.dispatch.engine.TEST.TEST-215.issue.status_changed", wire)
	}
	if err := status(10, 3, "in_progress", "backlog"); err != nil {
		t.Fatal(err)
	}
	if err := status(11, 3, "backlog", "todo"); err != nil {
		t.Fatal(err)
	}
	if err := status(9, 2, "todo", "in_progress"); err != nil {
		t.Fatal(err)
	}
	if err := w.recordEngineReceipt(ctx, oldClaim); !errors.Is(err, claim.SameAgentRefusal) {
		t.Errorf("late old-epoch receipt was not refused: %v", err)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		old, ok, err := record.ReadSessionAttempt(ctx, tx, oldID)
		if err != nil || !ok || old.State != record.SessionEnded || old.ReceiptAt == nil || !old.ReceiptAt.Equal(now.Truncate(time.Microsecond)) || old.EndedAt == nil {
			t.Errorf("old attempt was not retired without receipt: %+v, %t, %v", old, ok, err)
		}
		current, ok, err := record.ReadSessionAttempt(ctx, tx, newID)
		if err != nil || !ok || current.State != record.SessionStarting || current.LaunchGeneration != 7 {
			t.Errorf("current attempt or its launch count changed: %+v, %t, %v", current, ok, err)
		}
		var wait string
		if err := tx.QueryRow(ctx, `select state from declared_waits where attempt_id = $1 and wait_id = $2`, oldID, waitID).Scan(&wait); err != nil || wait != "superseded" {
			t.Errorf("old wait state = %q, error %v; want superseded", wait, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	request, ok, err := record.ReadEngineRequest(ctx, w.pool, requestID)
	if err != nil || !ok || request.State != "cancelled" || rowsOf(t, w.pool, record.OutboxKindEngineRequest) != 0 {
		t.Errorf("old request or its outbox row survived: %+v, %t, %v", request, ok, err)
	}
}
