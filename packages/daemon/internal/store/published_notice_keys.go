package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const publishedNoticeKeySource = "outbox-notice-published"

// PublishedNoticeKeyRetention is how long the daemon keeps a key it published an architect's notice
// under. A notice Envoy stores of that publish can come long after Envoy's 72-hour stream dropped
// the message: the role service ends a copy that has not landed after 73 hours, and stores its lost
// notice later still while a store is full. Seven days is 95 hours past that end.
const PublishedNoticeKeyRetention = 7 * 24 * time.Hour

// KeepPublishedNoticeKey records key, the dedupe key the outbox publishes an architect's notice
// under, in a transaction of its own before each publish, so a report of that publish, a listener's
// or a notice Envoy stores, finds it, one a daemon reads after its restart too. A key kept already,
// an earlier attempt's or the key of the row a copy copies, is kept from this attempt on, since a
// report of a retry's forward can come a retention after that retry. The same transaction deletes
// the keys kept longer than PublishedNoticeKeyRetention, both read on Postgres's clock
// (processed_at).
func KeepPublishedNoticeKey(ctx context.Context, pool TxPool, key string) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < now() - make_interval(secs => $2)`,
			publishedNoticeKeySource, PublishedNoticeKeyRetention.Seconds()); err != nil {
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

// PublishedNoticeKeyKept is whether the outbox published an architect's notice under key within
// PublishedNoticeKeyRetention (KeepPublishedNoticeKey), read as ReadOnly reads: in the caller's open
// transaction where there is one, a stored notice's fact transaction among them.
func PublishedNoticeKeyKept(ctx context.Context, pool TxPool, key string) (bool, error) {
	return ReadOnly(ctx, pool, "read whether the notice key "+key+" was published", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
			where source = $1 and event_id = $2 and processed_at >= now() - make_interval(secs => $3))`,
			publishedNoticeKeySource, key, PublishedNoticeKeyRetention.Seconds()).Scan(&kept); err != nil {
			return false, fmt.Errorf("read whether the notice key %s was published: %w", key, err)
		}
		return kept, nil
	})
}
