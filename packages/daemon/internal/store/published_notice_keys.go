package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const publishedNoticeKeySource = "outbox-notice-published"

const PublishedNoticeKeyRetention = 7 * 24 * time.Hour

// KeepPublishedNoticeKey keeps key for PublishedNoticeKeyRetention from its latest keep. A key that
// names no creation time is not pruned, since a stored notice under it is taken at any age.
func KeepPublishedNoticeKey(ctx context.Context, pool TxPool, key string) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < now() - make_interval(secs => $2)
			and event_id !~ '^legion-outbox:[1-9][0-9]*$'`,
			publishedNoticeKeySource, PublishedNoticeKeyRetention.Seconds()); err != nil {
			return fmt.Errorf("delete the published notice keys past their retention: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2)
			on conflict (source, event_id) do update set processed_at = excluded.processed_at`, publishedNoticeKeySource, key); err != nil {
			return fmt.Errorf("keep the published notice key %s: %w", key, err)
		}
		return nil
	})
}

// ProcessedWithin reports whether source keeps eventID marked (record's MarkProcessed) within the
// last age. A copy of a closed-child check notice lives 72 hours from its mark.
func ProcessedWithin(ctx context.Context, pool TxPool, source, eventID string, age time.Duration) (bool, error) {
	return ReadOnly(ctx, pool, "read an event's mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
			where source = $1 and event_id = $2 and processed_at >= now() - make_interval(secs => $3))`,
			source, eventID, age.Seconds()).Scan(&kept); err != nil {
			return false, fmt.Errorf("read whether %s event %s was marked within %s: %w", source, eventID, age, err)
		}
		return kept, nil
	})
}

func PublishedNoticeKeyKept(ctx context.Context, pool TxPool, key string) (bool, error) {
	return ReadOnly(ctx, pool, "read a published notice key", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from processed_events
			where source = $1 and event_id = $2 and processed_at >= now() - make_interval(secs => $3))`,
			publishedNoticeKeySource, key, PublishedNoticeKeyRetention.Seconds()).Scan(&kept); err != nil {
			return false, fmt.Errorf("read whether the notice key %s was published: %w", key, err)
		}
		return kept, nil
	})
}
