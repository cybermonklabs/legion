package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A prior token identifies the launch an older shim belongs to, but the claim must be read in
// its current shape so a restarted daemon can fence that launch against the current generation.
func (s *Store) ClaimByPriorBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, uint64, bool, error) {
	var c supervise.Claim
	var generation int64
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var token string
		if err := tx.QueryRow(ctx, `select claim_token, generation from claim_boot_tokens where boot_token_hash = $1`, hash).Scan(&token, &generation); err != nil {
			return err
		}
		var err error
		c, err = scanClaim(tx.QueryRow(ctx, claimSelect+" where c.token = $1", token))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, 0, false, nil
	}
	if err != nil {
		return supervise.Claim{}, 0, false, fmt.Errorf("read the launch of a previous boot token: %w", err)
	}
	return c, uint64(generation), true, nil
}
