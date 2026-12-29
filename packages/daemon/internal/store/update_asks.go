package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (s *Store) QueuedUpdateAsks(ctx context.Context, issue, round string) (QueuedAsks, error) {
	queued := QueuedAsks{}
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select coalesce(payload->>'claim',
				'legion-' || lower(split_part(issue, '-', 1)) || '-' || lower(issue) || '-' || (payload->>'role'))
			from outbox where issue = $1 and kind = 'update_ask' and payload->>'round' = $2`, issue, round)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var token claim.Token
			if err := rows.Scan(&token); err != nil {
				return err
			}
			queued[token] = true
		}
		return rows.Err()
	})
	if err != nil {
		return QueuedAsks{}, fmt.Errorf("read the queued update asks of %s for %s: %w", issue, round, err)
	}
	return queued, nil
}

type QueuedAsks map[claim.Token]bool

func (q QueuedAsks) Of(c supervise.Claim) bool { return q[c.Token] }
