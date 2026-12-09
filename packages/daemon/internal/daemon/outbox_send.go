package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// sendDeferred is an absolute local evaluation target, not another observation of the original
// relative HTTP 429. It deliberately unwraps no publish error, so evaluating a held send cannot
// add the same server wait again. Validity and expiry checks run before this gate on every try.
type sendDeferred struct{ at time.Time }

func (d sendDeferred) Error() string {
	return "role publication waits until " + d.at.UTC().Format(time.RFC3339Nano)
}
func (sendDeferred) Is(err error) bool { return err == wait.ErrWaiting }
func (sendDeferred) Routine() bool     { return true }

// boundedRoleRetry carries the applicable end already read by keptRoleMessageEnded. It is not
// persisted state: the next evaluation re-reads LastReady and wake-coming before deciding an end.
type boundedRoleRetry struct {
	err error
	at  time.Time
}

func (e boundedRoleRetry) Error() string { return e.err.Error() }
func (e boundedRoleRetry) Unwrap() error { return e.err }

func (r *outbox) beforeRoleSend(ctx context.Context, row record.OutboxRow) error {
	var state record.OutboxSendState
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		state, err = r.records.OutboxSendState(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return err
	}
	if !state.Leased {
		return record.ErrOutboxLeaseLost
	}
	if state.Ended {
		return record.ErrNoticeEnded
	}
	if state.RetryAfterAt != nil && state.RetryAfterAt.After(r.clockNow()) {
		return sendDeferred{at: *state.RetryAfterAt}
	}
	return nil
}

// noticeEndedLocally is a Notice row whose own execution already ran its pre-end action (such as
// supersededKept, parkDecision or a final-refusal log) and now commits its logical terminal end
// beside its leased finish. Bare record.ErrNoticeEnded instead marks a surviving continuation
// that observed state.Ended and still must run its own kept-claim hand-over before finishing.
type noticeEndedLocally struct{}

func (noticeEndedLocally) Error() string { return record.ErrNoticeEnded.Error() }
func (noticeEndedLocally) Unwrap() error { return record.ErrNoticeEnded }

// finishEndedNotice preserves a surviving continuation's existing claim hand-over before
// finalizing its own lease. Its terminal marker and physical finish commit together. A stale
// lease changes no decision, marker or row; a successful send never enters this path and remains
// eligible for the existing receipt-timeout/exception rehold.
func (r *outbox) finishEndedNotice(ctx context.Context, row record.OutboxRow, handOverKept bool) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return err
	}
	notice, ok := payload.(record.Notice)
	if !ok {
		return fmt.Errorf("logical Notice end on outbox kind %s", row.Kind)
	}
	var leased bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		leased, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return err
	}
	if !leased {
		return nil
	}
	_, key := notice.Published(row.ID)
	if notice.CatchUp != nil && notice.CatchUp.Kept != nil {
		if err := r.settleTold(ctx, row, notice); err != nil {
			return err
		}
		if handOverKept {
			if err := r.supersededKept(ctx, row.Issue, row.ID, key); err != nil {
				return err
			}
		}
	}
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return err
		}
	}
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.EndNotice(ctx, tx, row, r.clockNow()); err != nil {
			return err
		}
		if step := ownerStepOfRow(row); step != nil {
			return r.finishOwnerStep(ctx, tx, row, *step)
		}
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if errors.Is(err, record.ErrOutboxLeaseLost) {
		return nil
	}
	return err
}

func (r *outbox) endReportedNotice(ctx context.Context, reported reportedNotice) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if reported.claims != 0 && reported.notice.CatchUp != nil && reported.notice.CatchUp.Kept != nil {
			if err := intake.SerializeFacts(ctx, tx); err != nil {
				return err
			}
			if err := record.LockKeptClaims(ctx, tx, reported.claims); err != nil {
				return err
			}
		}
		if err := record.EndNoticeSend(ctx, tx, reported.row, r.clockNow()); err != nil {
			return err
		}
		store.OnCommit(ctx, func() { r.wake(reported.issue, record.OutboxKindNotice) })
		return nil
	})
}

func (r *outbox) clockNow() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}
