package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const PublishedControllerNoticeRetention = 72 * time.Hour

type PublishedNotice struct {
	Issue   string
	Payload []byte
	Key     string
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

func ExpirePublishedControllerNotices(ctx context.Context, pool TxPool, project string, now time.Time) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from published_controller_notices where project = $1 and published_at < $2`,
			project, now.Add(-PublishedControllerNoticeRetention))
		return err
	})
}

func PublishedControllerNotice(ctx context.Context, pool TxPool, project string, id int64, now time.Time) (PublishedNotice, bool, error) {
	type found struct {
		notice PublishedNotice
		ok     bool
	}
	read, err := ReadOnly(ctx, pool, "read a published controller notice", func(ctx context.Context, tx pgx.Tx) (found, error) {
		var notice PublishedNotice
		var payload string
		err := tx.QueryRow(ctx, `select issue, payload::text, coalesce(payload->>'key', '') from published_controller_notices
			where id = $1 and project = $2 and published_at >= $3`,
			id, project, now.Add(-PublishedControllerNoticeRetention)).Scan(&notice.Issue, &payload, &notice.Key)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return found{}, nil
		case err != nil:
			return found{}, fmt.Errorf("read the controller notice of outbox row %d for %s: %w", id, project, err)
		}
		notice.Payload = []byte(payload)
		return found{notice: notice, ok: true}, nil
	})
	return read.notice, read.ok, err
}
