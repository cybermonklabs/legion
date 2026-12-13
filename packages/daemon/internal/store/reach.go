package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ClaimReach bypasses the machine's boot snapshot because the mark can change independently.
func (s *Store) ClaimReach(ctx context.Context, token claim.Token) (supervise.Reach, error) {
	var reach supervise.Reach
	var encoded []byte
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select reach from claims where token = $1`, string(token)).Scan(&encoded)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Reach{}, nil
	}
	if err != nil {
		return supervise.Reach{}, fmt.Errorf("read the reach record of claim %s: %w", token, err)
	}
	if err := json.Unmarshal(encoded, &reach); err != nil {
		return supervise.Reach{}, fmt.Errorf("read the reach record of claim %s: decode it: %w", token, err)
	}
	return reach, nil
}

// PutClaimReach leaves the committed relaunch allowance to the claim-write transaction.
func (s *Store) PutClaimReach(ctx context.Context, token claim.Token, reach supervise.Reach) (bool, error) {
	encoded, err := json.Marshal(reach)
	if err != nil {
		return false, fmt.Errorf("put the reach record of claim %s: encode it: %w", token, err)
	}
	var known bool
	err = Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update claims set reach = $2, updated_at = now() where token = $1`, string(token), encoded)
		known = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, fmt.Errorf("put the reach record of claim %s: %w", token, err)
	}
	return known, nil
}
