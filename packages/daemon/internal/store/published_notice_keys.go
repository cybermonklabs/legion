package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// publishedNoticeKeys is the processed_events source of the dedupe keys the outbox publishes an
// architect's notice under (KeepPublishedNoticeKey). A listener reports a role-lane forward it
// could not complete under the key the publish carried, after the notice's outbox row is gone, and
// the daemon takes a report under a key with a time (record.OutboxPublishKey) as its own only where
// this store kept that key (the daemon's exceptionNotice): a store made afresh, restored or cloned
// counts its row ids on from a number another store's daemon published under.
const publishedNoticeKeys = "outbox-notice-published"

// publishedNoticeKeyRetention, in seconds, is how long a published notice's key is kept:
// PublishedControllerNoticeRetention, the stream's own retention, past which no listener reports a
// forward of it.
var publishedNoticeKeyRetention = PublishedControllerNoticeRetention.Seconds()

// KeepPublishedNoticeKey records key, the dedupe key the outbox publishes an architect's notice
// under, in a transaction of its own before each publish, so a listener's report of that publish
// always finds it, a report a daemon reads after its restart too. A key kept already, an earlier
// attempt's or the key of the row a copy copies, stays as it was. The same transaction deletes the
// keys kept longer than the retention, both read on Postgres's clock (processed_at).
func KeepPublishedNoticeKey(ctx context.Context, pool TxPool, key string) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < now() - $2::float8 * interval '1 second'`,
			publishedNoticeKeys, publishedNoticeKeyRetention); err != nil {
			return fmt.Errorf("delete the published notice keys past their retention: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict (source, event_id) do nothing`,
			publishedNoticeKeys, key); err != nil {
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
			where source = $1 and event_id = $2 and processed_at >= now() - $3::float8 * interval '1 second')`,
			publishedNoticeKeys, key, publishedNoticeKeyRetention).Scan(&kept); err != nil {
			return false, fmt.Errorf("read whether the notice key %s was published: %w", key, err)
		}
		return kept, nil
	})
}
