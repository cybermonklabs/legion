package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const PublishedControllerNoticeRetention = 72 * time.Hour

const controllerNoticeWithdrawnSource = "controller-notice-withdrawn"

type PublishedNotice struct {
	Issue   string
	Payload []byte
}

func RetainControllerNotice(ctx context.Context, pool TxPool, project string, id int64, issue string, notice []byte, at time.Time) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from published_controller_notices where project = $1 and published_at < $2`,
			project, at.Add(-PublishedControllerNoticeRetention)); err != nil {
			return fmt.Errorf("delete the controller notices of %s past their retention: %w", project, err)
		}
		if _, err := tx.Exec(ctx, `insert into published_controller_notices (id, project, issue, payload, published_at)
			values ($1, $2, $3, $4::jsonb, $5)
			on conflict (id) do update set payload = excluded.payload, published_at = excluded.published_at`,
			id, project, issue, string(notice), at); err != nil {
			return fmt.Errorf("record the controller notice of outbox row %d for %s: %w", id, issue, err)
		}
		return nil
	})
}

func PublishedControllerNotice(ctx context.Context, pool TxPool, project string, id int64, key string, now time.Time) (PublishedNotice, bool, error) {
	type found struct {
		notice PublishedNotice
		ok     bool
	}
	read, err := ReadOnly(ctx, pool, "read a published controller notice", func(ctx context.Context, tx pgx.Tx) (found, error) {
		var issue, payload string
		err := tx.QueryRow(ctx, `select issue, payload::text from published_controller_notices
			where id = $1 and project = $2 and published_at >= $3 and ($4 = '' or payload->>'key' = $4)`,
			id, project, now.Add(-PublishedControllerNoticeRetention), key).Scan(&issue, &payload)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return found{}, nil
		case err != nil:
			return found{}, fmt.Errorf("read the controller notice of outbox row %d for %s: %w", id, project, err)
		}
		return found{notice: PublishedNotice{Issue: issue, Payload: []byte(payload)}, ok: true}, nil
	})
	return read.notice, read.ok, err
}

func PendingControllerWithdrawals(ctx context.Context, pool TxPool, project string, kinds []string, now time.Time, limit int) ([]string, error) {
	if len(kinds) == 0 || limit <= 0 {
		return nil, nil
	}
	return ReadOnly(ctx, pool, "read pending controller withdrawals", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select distinct retained.payload->>'key' as key
			from published_controller_notices retained
			where retained.project = $1 and retained.published_at >= $2
				and retained.payload->>'kind' = any($3::text[])
				and jsonb_typeof(retained.payload->'key') = 'string' and retained.payload->>'key' <> ''
				and not exists (
					select 1 from processed_events processed
					where processed.source = $4 and processed.event_id = retained.payload->>'key'
				)
			order by key limit $5`, project, now.Add(-PublishedControllerNoticeRetention), kinds, controllerNoticeWithdrawnSource, limit)
		if err != nil {
			return nil, fmt.Errorf("query pending controller withdrawals for %s: %w", project, err)
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func MarkControllerWithdrawn(ctx context.Context, pool TxPool, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id)
			select $1, key from unnest($2::text[]) as keys(key)
			on conflict (source, event_id) do nothing`, controllerNoticeWithdrawnSource, keys); err != nil {
			return fmt.Errorf("mark controller notices withdrawn: %w", err)
		}
		return nil
	})
}
