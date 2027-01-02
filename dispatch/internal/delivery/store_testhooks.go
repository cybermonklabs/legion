//go:build testhooks

package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func UpsertPullRequest(ctx context.Context, pool *store.Pool, pr DeliveryPullRequest) error {
	return duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if claimed, err := claimEffect(ctx, tx, effectPullRequest); err != nil || !claimed {
			return err
		}
		return upsertPullRequestRow(ctx, tx, pr, false, nil)
	})
}
