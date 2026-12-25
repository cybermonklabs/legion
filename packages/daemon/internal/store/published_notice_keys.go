package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const publishedNoticeKeySource = "outbox-notice-published"

func PublishedNoticeKeyKept(ctx context.Context, pool TxPool, key string) (bool, error) {
	return ReadOnly(ctx, pool, "read a published notice key", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
			where source = $1 and event_id = $2 and processed_at >= now() - make_interval(secs => $3))`,
			publishedNoticeKeySource, key, PublishedControllerNoticeRetention.Seconds()).Scan(&kept); err != nil {
			return false, fmt.Errorf("read whether the notice key %s was published: %w", key, err)
		}
		return kept, nil
	})
}

func DeleteExpiredPublishedNoticeKeys(ctx context.Context, pool TxPool) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from processed_events
			where source = $1 and processed_at < now() - make_interval(secs => $2)`,
			publishedNoticeKeySource, PublishedControllerNoticeRetention.Seconds()); err != nil {
			return fmt.Errorf("delete expired legacy notice keys: %w", err)
		}
		return nil
	})
}
