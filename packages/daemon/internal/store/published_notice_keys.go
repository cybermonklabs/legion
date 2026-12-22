package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const publishedNoticeKeySource = "outbox-notice-published"

// PublishedNoticeKeyKept checks whether an older daemon published an architect
// notice under key within the retention window. A queued copy uses this proof
// to keep its original dated key.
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

// DeleteExpiredPublishedNoticeKeys uses the same database clock and retention window
// as PublishedNoticeKeyKept. It leaves other sources' processed events alone.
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
