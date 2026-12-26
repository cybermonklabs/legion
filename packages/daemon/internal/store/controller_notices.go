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
}

func ExpirePublishedControllerNotices(ctx context.Context, pool TxPool, project string, now time.Time) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from published_controller_notices where project = $1 and published_at < $2`,
			project, now.Add(-PublishedControllerNoticeRetention))
		return err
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
