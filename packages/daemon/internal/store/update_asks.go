package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *Store) QueuedUpdateAsks(ctx context.Context, issue, round string) (QueuedAsks, error) {
	queued := QueuedAsks{}
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select coalesce(payload->>'claim',
				'legion-' || lower(split_part(issue, '-', 1)) || '-' || lower(issue) || '-' || (payload->>'role')), created_at
			from outbox where issue = $1 and kind = 'update_ask' and payload->>'round' = $2`, issue, round)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var token claim.Token
			var written time.Time
			if err := rows.Scan(&token, &written); err != nil {
				return err
			}
			if written.After(queued[token]) {
				queued[token] = written
			}
		}
		return rows.Err()
	})
	if err != nil {
		return QueuedAsks{}, fmt.Errorf("read the queued update asks of %s for %s: %w", issue, round, err)
	}
	return queued, nil
}

type QueuedAsks map[claim.Token]time.Time

func (q QueuedAsks) Of(c supervise.Claim) bool {
	written, queued := q[c.Token]
	return queued && !c.RoundOpenedAfter(written)
}
