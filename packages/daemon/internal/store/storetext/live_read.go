package storetext

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// LiveReadPageCost is a solid-state disk's random_page_cost. On a seed of 141,000 claims,
// 25,200 live, PostgreSQL 18's default planned the live reads as a parallel sequential scan,
// reading 17,998 shared blocks. This value chose claims_live and read 3,272 blocks; on a seed
// with live claims on every page it read 17,781 blocks, against 18,032 with the default plan.
// LiveRead scopes the setting to the read with a savepoint so no other statement retains it.
const LiveReadPageCost = "1.1"

// LiveRead confines the planner cost to the read and restores the caller's transaction setting.
func LiveRead[T any](ctx context.Context, tx pgx.Tx, read func() (T, error)) (T, error) {
	var zero T
	if _, err := tx.Exec(ctx, "savepoint claims_live_read"); err != nil {
		return zero, fmt.Errorf("read claims: open the savepoint of random_page_cost: %w", err)
	}
	var value T
	_, err := tx.Exec(ctx, "set local random_page_cost = "+LiveReadPageCost)
	if err != nil {
		err = fmt.Errorf("read claims: set random_page_cost: %w", err)
	} else {
		value, err = read()
	}
	if _, undone := tx.Exec(ctx, "rollback to savepoint claims_live_read"); undone != nil {
		if err != nil {
			return value, err
		}
		return zero, fmt.Errorf("read claims: roll back the savepoint of random_page_cost: %w", undone)
	}
	if _, released := tx.Exec(ctx, "release savepoint claims_live_read"); released != nil && err == nil {
		return zero, fmt.Errorf("read claims: release the savepoint of random_page_cost: %w", released)
	}
	return value, err
}
