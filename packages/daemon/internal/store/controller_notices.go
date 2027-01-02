package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PublishedControllerNoticeRetention is how long a published notice of the controller can be read, and how long a copy of a
// closed-child check notice can go out after an earlier release queued it. The way back of migration 20261228153522 waits that
// long after the last copy was queued, so a longer time needs a longer wait there.
const PublishedControllerNoticeRetention = 72 * time.Hour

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
