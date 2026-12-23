package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// NoticeEndedSource is a logical telling's terminal end, not successful delivery and not one of
// its bounded exception-copy marks. The floor itself lives only in outbox.retry_after_at.
const NoticeEndedSource = "outbox-notice-ended"

var ErrNoticeEnded = errors.New("the logical notice ended without publication")

const noticeLogicalID = `coalesce((payload->>'resend_of')::bigint, id)`

// LockNoticeSend serializes short floor, rehold and finalization transactions by logical key.
// Callers transferring kept claims lock facts and their decision rows first. No caller holds
// this lock over HTTP, a goroutine join or any other external wait.
func LockNoticeSend(ctx context.Context, tx pgx.Tx, id int64) error {
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxNotice, OutboxKey(id)); err != nil {
		return fmt.Errorf("lock logical notice %s: %w", OutboxKey(id), err)
	}
	return nil
}

// LockKeptClaims takes existing ownership rows in the same stable issue/ref order as
// UnclaimedKept, before any logical-key or outbox-row lock. A copy may then move those claims
// without waiting for an unlocked decision while holding its logical key.
func LockKeptClaims(ctx context.Context, tx pgx.Tx, rows ...int64) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions where claimed_by = any($1)
		order by issue, ref for update`, rows); err != nil {
		return fmt.Errorf("lock outbox decisions: %w", err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where claimed_by = any($1)
		order by issue for update`, rows); err != nil {
		return fmt.Errorf("lock outbox approvals: %w", err)
	}
	return nil
}

// NoticeSendState reads the current maximum floor and terminal marker of a logical Notice.
// A normal successful source may already be gone; its subsequent exception still uses this key.
func NoticeSendState(ctx context.Context, tx pgx.Tx, id int64) (OutboxSendState, error) {
	var state OutboxSendState
	if err := treelock.ProjectRead(ctx); err != nil {
		return state, err
	}
	err := tx.QueryRow(ctx, `select
		exists(select 1 from processed_events where source=$1 and event_id=$2),
		(select max(retry_after_at) from outbox where kind='notice' and `+noticeLogicalID+`=$3)`,
		NoticeEndedSource, OutboxKey(id), id).Scan(&state.Ended, &state.RetryAfterAt)
	if err != nil {
		return state, fmt.Errorf("read logical notice %s: %w", OutboxKey(id), err)
	}
	return state, nil
}

// OutboxSendState is one database snapshot of permission to send: current lease, current
// logical end and current floor. It takes no lock across the following external request.
func (s *Postgres) OutboxSendState(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (OutboxSendState, error) {
	var state OutboxSendState
	if err := treelock.ProjectRead(ctx); err != nil {
		return state, err
	}
	err := tx.QueryRow(ctx, `select $2::text <> '' and `+heldUnder("$2")+`,
		o.kind='notice' and exists(select 1 from processed_events where source=$3
			and event_id=$4 || coalesce((o.payload->>'resend_of')::bigint, o.id)),
		case when o.kind='notice' then (select max(copy.retry_after_at) from outbox copy
			where copy.kind='notice' and coalesce((copy.payload->>'resend_of')::bigint, copy.id)=coalesce((o.payload->>'resend_of')::bigint, o.id))
		else o.retry_after_at end from outbox o where o.id=$1`, id, leaseToken, NoticeEndedSource, outboxKeyPrefix).
		Scan(&state.Leased, &state.Ended, &state.RetryAfterAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxSendState{}, nil
	}
	if err != nil {
		return state, fmt.Errorf("read the send gate of outbox row %d: %w", id, err)
	}
	return state, nil
}

// lockNoticeRow discovers identity without a row lock, then takes decision and key locks before
// a finalizer can delete the physical row. Non-Notice rows retain their existing single-row path.
func lockNoticeRow(ctx context.Context, tx pgx.Tx, id int64, decisions bool) (int64, error) {
	var logical int64
	err := tx.QueryRow(ctx, `select `+noticeLogicalID+` from outbox where id=$1 and kind='notice'`, id).Scan(&logical)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if decisions {
		if err := LockKeptClaims(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	return logical, LockNoticeSend(ctx, tx, logical)
}

// LockNoticeBeforeRow takes, where outbox row id is a Notice, the locks a write of the row takes
// before the row itself (lockNoticeRow): with decisions, the decisions the row claims, then its
// logical key. A row of another kind, or one gone, takes nothing.
func LockNoticeBeforeRow(ctx context.Context, tx pgx.Tx, id int64, decisions bool) error {
	_, err := lockNoticeRow(ctx, tx, id, decisions)
	return err
}

// endLogicalNotice records the terminal marker without changing any floor or stealing another
// run's lease or kept decisions. Eligible unleased continuations holding no kept claims are
// removed; leased or kept-claim survivors stay for their own nonpublishing terminal evaluation,
// with unleased survivors made due at now even while their send floor stands.
func endLogicalNotice(ctx context.Context, tx pgx.Tx, id, keepID int64, now time.Time) error {
	if _, err := tx.Exec(ctx, `insert into processed_events (source,event_id) values ($1,$2)
		on conflict do nothing`, NoticeEndedSource, OutboxKey(id)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from outbox where kind='notice' and `+noticeLogicalID+`=$1
		and id <> $2 and lease_token=''
		and not exists(select 1 from parked_decisions where claimed_by=outbox.id)
		and not exists(select 1 from readmitted_approvals where claimed_by=outbox.id)`, id, keepID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update outbox set next_at=least(next_at,$2) where kind='notice'
		and `+noticeLogicalID+`=$1 and lease_token=''`, id, now)
	return err
}

// LockLeasedNotice holds Notice row for the rest of tx under the lease that ran it: the decisions
// it claims, its logical key and the row itself for update, in that order (lockNoticeRow), while
// row.LeaseToken still holds it. It answers the logical id, or ErrOutboxLeaseLost when the row is
// gone or another lease holds it, so a settlement its caller writes on the row's behalf beside it
// commits only under that lease and rolls back with it otherwise.
func LockLeasedNotice(ctx context.Context, tx pgx.Tx, row OutboxRow) (int64, error) {
	logical, err := lockNoticeRow(ctx, tx, row.ID, true)
	if err != nil {
		return 0, err
	}
	if logical == 0 {
		return 0, ErrOutboxLeaseLost
	}
	var held bool
	err = tx.QueryRow(ctx, `select true from outbox where id=$1 and `+heldUnder("$2")+` for update`, row.ID, row.LeaseToken).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrOutboxLeaseLost
	}
	if err != nil {
		return 0, err
	}
	return logical, nil
}

// EndNotice records a logical end under row's lease (LockLeasedNotice), and answers
// ErrOutboxLeaseLost, changing nothing, when the row is gone or another lease holds it.
func (s *Postgres) EndNotice(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) error {
	logical, err := LockLeasedNotice(ctx, tx, row)
	if err != nil {
		return err
	}
	return endLogicalNotice(ctx, tx, logical, row.ID, now)
}

// RetryOutbox atomically records one leased evaluation, preserving the longest observed server
// floor. A floor-gate deferral supplies EvaluateAt, not the original relative 429, so evaluating
// it again cannot extend the server wait. A stale lease changes nothing, including siblings.
func (s *Postgres) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, retry OutboxRetry) error {
	logical, err := lockNoticeRow(ctx, tx, id, false)
	if err != nil {
		return err
	}
	if logical != 0 {
		var held bool
		err := tx.QueryRow(ctx, `select true from outbox where id=$1 and `+heldUnder("$2")+` for update`, id, leaseToken).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		state, err := NoticeSendState(ctx, tx, logical)
		if err != nil {
			return err
		}
		if state.Ended {
			return ErrNoticeEnded
		}
		if retry.RetryAfterAt != nil && (state.RetryAfterAt == nil || retry.RetryAfterAt.After(*state.RetryAfterAt)) {
			state.RetryAfterAt = retry.RetryAfterAt
		}
		if _, err := tx.Exec(ctx, `update outbox set retry_after_at=$2 where kind='notice' and `+noticeLogicalID+`=$1`, logical, state.RetryAfterAt); err != nil {
			return err
		}
		retry.RetryAfterAt = state.RetryAfterAt
	}
	_, err = tx.Exec(ctx, `update outbox set attempts=attempts+1,
		retry_after_at=greatest(retry_after_at,$6::timestamptz),
		next_at=least(greatest($3::timestamptz,retry_after_at,$6::timestamptz),$7::timestamptz),
		last_error=$4, awaits_pod_since=case when $5::timestamptz is null then null else coalesce(awaits_pod_since,$5::timestamptz) end,
		lease_token='', lease_until=null where id=$1 and `+heldUnder("$2"),
		id, leaseToken, retry.NextAt, storetext.FarSideError(retry.LastError), retry.AwaitsPodAt, retry.RetryAfterAt, retry.EvaluateAt)
	if err != nil {
		return fmt.Errorf("retry outbox row %d: %w", id, err)
	}
	return nil
}

// NoticeIssuesOfRows reads the notice lanes affected by dropping ids, before the drop can remove
// their rows. Claimed continuations that survive the drop still need their lanes woken.
func NoticeIssuesOfRows(ctx context.Context, tx pgx.Tx, ids []int64) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct issue from outbox where kind='notice' and id=any($1)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func noticeKeysOfRows(ctx context.Context, tx pgx.Tx, ids []int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `select distinct `+noticeLogicalID+` from outbox
		where kind='notice' and id=any($1) order by 1`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func lockNoticeRows(ctx context.Context, tx pgx.Tx, ids []int64) error {
	keys, err := noticeKeysOfRows(ctx, tx, ids)
	if err != nil || len(keys) == 0 {
		return err
	}
	if err := LockKeptClaims(ctx, tx, ids...); err != nil {
		return err
	}
	for _, key := range keys {
		if err := LockNoticeSend(ctx, tx, key); err != nil {
			return err
		}
	}
	return nil
}

// EndNoticeSend ends a telling reported after its successful physical source already finished.
// Callers that transfer kept claims take their fact/decision locks before this logical-key lock.
func EndNoticeSend(ctx context.Context, tx pgx.Tx, id int64, now time.Time) error {
	if err := LockNoticeSend(ctx, tx, id); err != nil {
		return err
	}
	return endLogicalNotice(ctx, tx, id, 0, now)
}
