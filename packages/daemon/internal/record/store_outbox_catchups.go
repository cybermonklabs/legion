package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func LockCatchUps(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxCatchUp, issue); err != nil {
		return fmt.Errorf("lock the claims of the catch-ups of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	if err := LockCatchUps(ctx, tx, issue); err != nil {
		return nil, err
	}
	eligible := `kind = $1 and issue = $2 and payload->>'kind' = 'catch-up'
		and not exists (select 1 from processed_events where source = $3
			and event_id = $4 || coalesce((outbox.payload->>'resend_of')::bigint, outbox.id))
		and not (payload->'catch_up'->'kept' is not null and exists (select 1 from outbox live
			where live.kind = outbox.kind and live.issue = outbox.issue
			and coalesce((live.payload->>'resend_of')::bigint, live.id) = coalesce((outbox.payload->>'resend_of')::bigint, outbox.id)
			and live.lease_token <> ''))`
	args := []any{string(OutboxKindNotice), issue, KeptToldSource, outboxKeyPrefix}
	// Decide which groups are eligible before taking their keys. In particular, never wait for a
	// finishing leased kept telling's key while the caller holds the decisions that finish needs.
	candidates, err := tx.Query(ctx, `select id from outbox where `+eligible+` order by id`, args...)
	if err != nil {
		return nil, err
	}
	picked, err := pgx.CollectRows(candidates, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	if err := lockNoticeRows(ctx, tx, picked); err != nil {
		return nil, err
	}
	args = append(args, picked)
	rows, err := tx.Query(ctx, `delete from outbox where `+eligible+` and id=any($5)
		returning id, `+noticeLogicalID, args...)
	if err != nil {
		return nil, fmt.Errorf("drop the queued catch-ups of %s: %w", issue, err)
	}
	type droppedNotice struct{ id, logical int64 }
	dropped, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (droppedNotice, error) {
		var dropped droppedNotice
		err := row.Scan(&dropped.id, &dropped.logical)
		return dropped, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the dropped catch-ups of %s: %w", issue, err)
	}
	ids := make([]int64, 0, len(dropped))
	for _, row := range dropped {
		// Every key was taken before the DELETE, so this writes no marker for a group skipped
		// by the actual delete and takes no new lock after an outbox-row lock.
		if err := endLogicalNotice(ctx, tx, row.logical, time.Now().UTC()); err != nil {
			return nil, err
		}
		ids = append(ids, row.id)
	}
	return ids, nil
}

type CatchUpLetOut struct {
	At                  time.Time
	Turns               int
	Due                 time.Time
	PassedBy, LeftAhead int
	Late                time.Duration
}

func ReleaseHeldCatchUp(ctx context.Context, tx pgx.Tx, id int64, out CatchUpLetOut) (bool, error) {
	var due any
	if !out.Due.IsZero() {
		due = out.Due.UTC()
	}
	tag, err := tx.Exec(ctx, `update outbox set next_at = $3,
		payload = payload || jsonb_build_object('paced_turns', $4::int, 'paced_at', to_jsonb($3::timestamptz))
			|| jsonb_strip_nulls(jsonb_build_object('paced_due', $5::timestamptz, 'paced_passed_by', nullif($6::int, 0),
				'paced_left_ahead', nullif($7::int, 0), 'paced_late', nullif($8::bigint, 0)))
		where id = $1 and next_at = $2 and kind = 'notice' and payload->>'kind' = 'catch-up'`,
		id, CatchUpHeldAt, out.At.UTC(), out.Turns, due, out.PassedBy, out.LeftAhead, int64(out.Late))
	if err != nil {
		return false, fmt.Errorf("release held catch-up row %d: %w", id, err)
	}
	return tag.RowsAffected() != 0, nil
}

func CatchUpHeld(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1 and next_at = $2
		and kind = 'notice' and payload->>'kind' = 'catch-up')`, id, CatchUpHeldAt).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether catch-up row %d is still held: %w", id, err)
	}
	return held, nil
}
