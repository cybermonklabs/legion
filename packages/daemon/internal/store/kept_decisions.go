package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TransactTask runs write, which ends the message an earlier release left for the claim token, in one transaction. Where the claim
// or that message holds something a person decided, the transaction is TransactKept's. Every other such write takes no shared lock.
func (s *Store) TransactTask(ctx context.Context, token claim.Token, write func(context.Context, pgx.Tx) error) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var holds bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from parked_decisions where held_by_claim = $1)
				or exists (select 1 from readmitted_approvals where held_by_claim = $1)
				or exists (select 1 from pending_task_deliveries where claim_token = $1 and kept_decisions <> '{}'::jsonb)`, string(token)).Scan(&holds); err != nil {
			return fmt.Errorf("read whether %s holds what a person decided: %w", token, err)
		}
		if holds {
			return treelock.ErrNeedsExclusive
		}
		return write(ctx, tx)
	})
	if !errors.Is(err, treelock.ErrNeedsExclusive) {
		return err
	}
	return TransactKept(ctx, s.pool, "write a task that holds what a person decided", write)
}

func releaseKeptDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) error {
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, `update `+table+` set held_by_claim = null, held_by_delivery = null
			where held_by_claim = $1 and held_by_delivery = $2`, string(token), delivery); err != nil {
			return fmt.Errorf("leave what the delivery %s on %s held kept: %w", delivery, token, err)
		}
	}
	return nil
}
