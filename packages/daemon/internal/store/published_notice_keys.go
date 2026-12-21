package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const publishedNoticeKeySource = "outbox-notice-published"

// KeepPublishedNoticeKey records key, the dedupe key the outbox publishes an architect's notice
// under, in a transaction of its own before each publish, so a listener's report of that publish
// always finds it, a report a daemon reads after its restart too. A key kept already, an earlier
// attempt's or the key of the row a copy copies, is kept from this attempt on: a row can retry for
// most of the retention before a publish of it is forwarded, and the report of that forward can
// come a whole retention after it. The same transaction deletes the keys kept longer than
// PublishedControllerNoticeRetention, both read on Postgres's clock (processed_at).
func KeepPublishedNoticeKey(ctx context.Context, pool TxPool, key string) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < now() - make_interval(secs => $2)`,
			publishedNoticeKeySource, PublishedControllerNoticeRetention.Seconds()); err != nil {
			return fmt.Errorf("delete the published notice keys past their retention: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2)
			on conflict (source, event_id) do update set processed_at = excluded.processed_at`,
			publishedNoticeKeySource, key); err != nil {
			return fmt.Errorf("keep the published notice key %s: %w", key, err)
		}
		return nil
	})
}

// PublishedNoticeKeyKept is whether the outbox published an architect's notice under key within the
// retention (KeepPublishedNoticeKey).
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
