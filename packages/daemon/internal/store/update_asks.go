package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const UpdateAskFallbackSource = "outbox-update-ask-fallback"

func UpdateAskFallbackID(token claim.Token, round string, opened time.Time) string {
	stamp := int64(0)
	if !opened.IsZero() {
		stamp = opened.UnixMicro()
	}
	return string(token) + "/" + round + "/" + strconv.FormatInt(stamp, 10)
}

func (s *Store) QueuedUpdateAsks(ctx context.Context, issue, round string) (QueuedAsks, error) {
	queued := QueuedAsks{}
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select coalesce(payload->>'claim',
				'legion-' || lower(split_part(issue, '-', 1)) || '-' || lower(issue) || '-' || (payload->>'role'))
			from outbox where issue = $1 and kind = 'update_ask' and payload->>'round' = $2
			union all
			select c.token from claims c
			join processed_events event on event.source = $3 and event.event_id =
				c.token || '/' || c.update_round || '/' || coalesce((extract(epoch from c.update_opened_at) * 1000000)::bigint, 0)::text
			where c.issue = $1 and c.update_round = $2`, issue, round, UpdateAskFallbackSource)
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
