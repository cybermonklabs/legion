package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type sendDeferred struct{ at time.Time }

func (d sendDeferred) Error() string {
	return "role publication waits until " + d.at.UTC().Format(time.RFC3339Nano)
}
func (sendDeferred) Is(err error) bool { return err == wait.ErrWaiting }

func (d sendDeferred) scheduleRetry(_ time.Time, retry *record.OutboxRetry) {
	retry.NextAt = d.at
	retry.EvaluateAt = &d.at
}

type boundedRoleRetry struct {
	err error
	at  time.Time
}

func (e boundedRoleRetry) Error() string { return e.err.Error() }
func (e boundedRoleRetry) Unwrap() error { return e.err }

func (e boundedRoleRetry) scheduleRetry(now time.Time, retry *record.OutboxRetry) {
	scheduleOutboxRetry(e.err, now, retry)
	if e.at.After(now) && (retry.EvaluateAt == nil || e.at.Before(*retry.EvaluateAt)) {
		retry.EvaluateAt = &e.at
	}
}

type listenerRetry struct{ err error }

func (e listenerRetry) Error() string { return e.err.Error() }
func (e listenerRetry) Unwrap() error { return e.err }

func (e listenerRetry) scheduleRetry(now time.Time, retry *record.OutboxRetry) {
	if after := notify.RetryAfter(e.err, now); after > 0 {
		retry.RetryAfterAt = new(now.Add(after))
	}
}

func withListenerRetry(err error) error {
	if err == nil {
		return nil
	}
	var after notify.ErrRetryAfter
	if errors.As(err, &after) {
		return listenerRetry{err: err}
	}
	return err
}

func (r *outbox) beforeRoleSend(ctx context.Context, row record.OutboxRow) error {
	var state record.OutboxSendState
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		state, err = r.records.OutboxSendState(ctx, tx, row.ID, row.LeaseToken)
		return err
	}); err != nil {
		return err
	}
	return roleSendPermission(state, r.clockNow())
}

func roleSendPermission(state record.OutboxSendState, now time.Time) error {
	if !state.Leased {
		return record.ErrOutboxLeaseLost
	}
	if err := state.EndStops(now); err != nil {
		return err
	}
	if state.RetryAfterAt != nil && state.RetryAfterAt.After(now) {
		return wait.Routine(sendDeferred{at: *state.RetryAfterAt})
	}
	return nil
}

type noticeEndedLocally struct {
	outcome string
}

func (noticeEndedLocally) Error() string { return record.ErrNoticeEnded.Error() }
func (noticeEndedLocally) Unwrap() error { return record.ErrNoticeEnded }

type settleLocks struct {
	kept     bool
	handOver bool
}

func (l settleLocks) takesKept() bool { return l.kept || l.handOver }

func (r *outbox) lockSettlement(ctx context.Context, tx pgx.Tx, issue string, claims int64, lock settleLocks) error {
	if !lock.takesKept() {
		return nil
	}
	if err := treelock.Ensure(ctx, tx); err != nil {
		return fmt.Errorf("serialize the settlement with every fact: %w", err)
	}
	tree, err := r.treeOfIssue(ctx, tx, issue)
	if err != nil {
		return err
	}
	trees := []string{tree}
	if lock.handOver {
		claimed, err := record.KeptClaimTrees(ctx, tx, claims)
		if err != nil {
			return err
		}
		trees = append(trees, claimed...)
	}
	if err := record.LockKept(ctx, tx, record.KeptSet{Trees: trees, ClaimedBy: claims, CatchUps: lock.handOver}); err != nil {
		return err
	}
	if lock.handOver {
		if err := record.LockCatchUps(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

func (r *outbox) leasedSettle(ctx context.Context, row record.OutboxRow, lock settleLocks, write func(context.Context, pgx.Tx) error) error {
	settle := func(ctx context.Context, tx pgx.Tx) error {
		if err := r.lockSettlement(ctx, tx, row.Issue, row.ID, lock); err != nil {
			return err
		}
		if _, err := record.LockLeasedNotice(ctx, tx, row); err != nil {
			return err
		}
		return write(ctx, tx)
	}
	if lock.takesKept() {
		return store.TransactScoped(ctx, r.pool, "settle what a notice named", treelock.Exclusive(), settle)
	}
	return store.Transact(ctx, r.pool, settle)
}

const noticeAnswerLostLine = "outbox notice finished: its logical notice ended, and the answer to its first publish was not recovered within the stream's duplicate window"

func (r *outbox) finishEndedNotice(ctx context.Context, row record.OutboxRow, ended error) error {
	var local noticeEndedLocally
	handOverKept := !errors.As(ended, &local)
	noReader, err := r.noReaderEnd(row, local.outcome)
	if err != nil {
		return err
	}
	var told func()
	var passed record.RecoveryWindowPassed
	windowPassed := errors.As(ended, &passed)
	if windowPassed {
		var key string
		if first := row.FirstPublish; first != nil {
			key = first.DedupeKey
		}
		told = func() {
			r.log.Error(noticeAnswerLostLine, "row", row.ID, "issue", row.Issue, "key", key, "sent_at", passed.SentAt, "window", record.RecoveryWindow)
		}
	}
	err = r.endNotice(ctx, row, handOverKept, handOverKept && !windowPassed, noReader, told)
	if errors.Is(err, record.ErrOutboxLeaseLost) {
		return nil
	}
	return err
}

func (r *outbox) endNotice(ctx context.Context, row record.OutboxRow, handOverKept, endedBefore bool, follow func(context.Context, pgx.Tx) error, told func()) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return err
	}
	notice, ok := payload.(record.Notice)
	if !ok {
		return fmt.Errorf("logical Notice end on outbox kind %s", row.Kind)
	}
	if r.failFinish != nil {
		if err := r.failFinish(row); err != nil {
			return err
		}
	}
	kept := notice.CatchUp != nil && notice.CatchUp.Kept != nil
	lock := settleLocks{kept: kept, handOver: kept && handOverKept}
	_, key := notice.Published(row.ID)
	end := func(ctx context.Context, tx pgx.Tx) error {
		if follow != nil {
			if err := follow(ctx, tx); err != nil {
				return err
			}
		}
		if err := r.lockSettlement(ctx, tx, row.Issue, row.ID, lock); err != nil {
			return err
		}
		if err := r.endLeasedNotice(ctx, tx, row); err != nil {
			return err
		}
		if endedBefore {
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notice finished: its logical notice already ended",
					"row", row.ID, "kind", notice.Kind, "issue", row.Issue)
			})
		}
		if told != nil {
			pg.OnCommit(ctx, told)
		}
		if lock.kept {
			if err := r.settleToldIn(ctx, tx, row, notice); err != nil {
				return fmt.Errorf("tell the decisions the catch-up of %s named: %w", row.Issue, err)
			}
		}
		if lock.handOver {
			if err := r.supersededKeptIn(ctx, tx, row.ID, key); err != nil {
				return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", row.ID, row.Issue, err)
			}
		}
		if step := ownerStepOfRow(row); step != nil {
			return r.finishOwnerStep(ctx, tx, row, *step)
		}
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	}
	if follow != nil || lock.takesKept() {
		return store.TransactScoped(ctx, r.pool, "end a notice", treelock.Exclusive(), end)
	}
	return store.Transact(ctx, r.pool, end)
}

func (r *outbox) endReportedNoticeIn(ctx context.Context, tx pgx.Tx, reported reportedNotice) error {
	if reported.leased.ID == 0 {
		if err := record.EndNoticeSend(ctx, tx, reported.row, r.clockNow()); err != nil {
			return err
		}
	} else if err := r.endLeasedNotice(ctx, tx, reported.leased); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { r.wake(reported.issue, record.OutboxKindNotice) })
	return nil
}

func (r *outbox) endLeasedNotice(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if err := r.records.EndNotice(ctx, tx, row, r.clockNow()); err != nil {
		return err
	}
	return r.recordOwedNotice(ctx, tx, row)
}

func (r *outbox) clockNow() time.Time {
	if r.now != nil {
		return r.now().UTC()
	}
	return time.Now().UTC()
}
