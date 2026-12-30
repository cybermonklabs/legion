package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const publishedNoticeKeySource = "outbox-notice-published"

const PublishedNoticeKeyRetention = 7 * 24 * time.Hour

func KeepPublishedNoticeKey(ctx context.Context, pool TxPool, key string) error {
	return KeepPublishedNotice(ctx, pool, key, nil)
}

// KeepPublishedNotice keeps key as KeepPublishedNoticeKey does and, when offered is not nil, the
// notice its publish offers, in the key's own row (processed_events.payload): a closed-child check
// notice keeps its issue and the outbox payload it was offered with, its proof included, since the
// plain notice it publishes holds no proof and its row is gone once published. The key and its notice
// are pruned together and live as long as each other: PublishedNoticeKeyRetention from the latest keep. A
// key that names no creation time is not pruned, since a report under it is taken at any age.
func KeepPublishedNotice(ctx context.Context, pool TxPool, key string, offered []byte) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and processed_at < now() - make_interval(secs => $2)
			and event_id !~ '^legion-outbox:[1-9][0-9]*$'`,
			publishedNoticeKeySource, PublishedNoticeKeyRetention.Seconds()); err != nil {
			return fmt.Errorf("delete the published notice keys past their retention: %w", err)
		}
		statement := `insert into processed_events (source, event_id) values ($1, $2)
			on conflict (source, event_id) do update set processed_at = excluded.processed_at`
		args := []any{publishedNoticeKeySource, key}
		if offered != nil {
			statement = `insert into processed_events (source, event_id, payload) values ($1, $2, $3)
				on conflict (source, event_id) do update set processed_at = excluded.processed_at, payload = excluded.payload`
			args = append(args, offered)
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			return fmt.Errorf("keep the published notice key %s: %w", key, err)
		}
		return nil
	})
}

// KeptPublishedNotice answers the notice kept with key by KeepPublishedNotice while the key is kept,
// within PublishedControllerNoticeRetention; offered is nil for a key kept with no notice.
func KeptPublishedNotice(ctx context.Context, pool TxPool, key string) (offered []byte, kept bool, err error) {
	return keptPublishedNotice(ctx, pool, key, PublishedControllerNoticeRetention)
}

// KeptPublishedWorkerNotice uses the worker notice key's full retention window.
func KeptPublishedWorkerNotice(ctx context.Context, pool TxPool, key string) (offered []byte, kept bool, err error) {
	return keptPublishedNotice(ctx, pool, key, PublishedNoticeKeyRetention)
}

func keptPublishedNotice(ctx context.Context, pool TxPool, key string, retention time.Duration) (offered []byte, kept bool, err error) {
	type found struct {
		offered []byte
		kept    bool
	}
	got, err := ReadOnly(ctx, pool, "read a published notice", func(ctx context.Context, tx pgx.Tx) (found, error) {
		var offered []byte
		err := tx.QueryRow(ctx, `select payload from processed_events
			where source = $1 and event_id = $2 and processed_at >= now() - make_interval(secs => $3)`,
			publishedNoticeKeySource, key, retention.Seconds()).Scan(&offered)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return found{}, nil
		case err != nil:
			return found{}, fmt.Errorf("read the notice published under %s: %w", key, err)
		}
		return found{offered: offered, kept: true}, nil
	})
	return got.offered, got.kept, err
}

// ProcessedWithin reports whether source keeps eventID marked (record's MarkProcessed) within the
// last age. A re-held copy of a closed-child check notice lives 72 hours from its mark.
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
