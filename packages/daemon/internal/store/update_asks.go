package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// QueuedUpdateAsks is every claim of issue whose ask of round still waits in the carrier: an
// update-ask raise (record.UpdateAsk) of that round the carrier has not finished, whatever its
// attempts so far. The carrier deletes a raise's identity when it finishes it, so a raise that is
// there is an ask still in flight: not yet published, waiting to publish again, or published with
// its claim's mark not yet written.
//
// The daemon's sweep reads it before it asks (internal/daemon's askRound), so one claim has one
// ask of a round in flight at a time. The sweep no longer marks a claim when it enqueues an ask:
// the outbox marks it once the ask reached a session (supervise's Machine.PublishUpdateAsk), and
// without this read every sweep between the enqueue and that mark would enqueue the claim again.
//
// Each raise is read by its stored claim, or its role's own token when the raise names none. A
// later change in the claim's role cannot redirect that ask to another claim.
//
// One read answers for every claim of the issue, through the raises' issue index
// (message_raises_issue_kind), so it costs one indexed query for an issue the sweep asks and
// nothing for one it does not.
func (s *Store) QueuedUpdateAsks(ctx context.Context, issue, round string) (QueuedAsks, error) {
	queued := QueuedAsks{}
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select coalesce(nullif(claim, ''),
				'legion-' || lower(split_part(issue, '-', 1)) || '-' || lower(issue) || '-' || role)
			from message_raises where issue = $1 and kind = 'update_ask' and refs->>'round' = $2`, issue, round)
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

// QueuedAsks is the claims an ask of one round is still queued for (QueuedUpdateAsks).
type QueuedAsks map[claim.Token]bool

// Of is whether an ask of the round still waits for c.
func (q QueuedAsks) Of(c supervise.Claim) bool { return q[c.Token] }
