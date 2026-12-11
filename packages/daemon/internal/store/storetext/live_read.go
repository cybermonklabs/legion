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

type plannerScope struct {
	open, set, rollback, release, name string
}

// LiveRead confines the planner cost to the read and restores the caller's transaction setting.
func LiveRead[T any](ctx context.Context, tx pgx.Tx, read func() (T, error)) (T, error) {
	return scopedRead(ctx, tx, plannerScope{
		open: "savepoint claims_live_read", set: "set local random_page_cost = " + LiveReadPageCost,
		rollback: "rollback to savepoint claims_live_read", release: "release savepoint claims_live_read",
		name: "random_page_cost",
	}, read)
}

// CustomPlanRead confines force_custom_plan to the read and restores the caller's transaction setting.
func CustomPlanRead[T any](ctx context.Context, tx pgx.Tx, read func() (T, error)) (T, error) {
	return scopedRead(ctx, tx, plannerScope{
		open: "savepoint claims_custom_plan", set: "set local plan_cache_mode = force_custom_plan",
		rollback: "rollback to savepoint claims_custom_plan", release: "release savepoint claims_custom_plan",
		name: "plan_cache_mode",
	}, read)
}

func scopedRead[T any](ctx context.Context, tx pgx.Tx, scope plannerScope, read func() (T, error)) (T, error) {
	var zero T
	if _, err := tx.Exec(ctx, scope.open); err != nil {
		return zero, fmt.Errorf("read claims: open the savepoint of %s: %w", scope.name, err)
	}
	var value T
	_, err := tx.Exec(ctx, scope.set)
	if err != nil {
		err = fmt.Errorf("read claims: set %s: %w", scope.name, err)
	} else {
		value, err = read()
	}
	if _, undone := tx.Exec(ctx, scope.rollback); undone != nil {
		if err != nil {
			return value, err
		}
		return zero, fmt.Errorf("read claims: roll back the savepoint of %s: %w", scope.name, undone)
	}
	if _, released := tx.Exec(ctx, scope.release); released != nil && err == nil {
		return zero, fmt.Errorf("read claims: release the savepoint of %s: %w", scope.name, released)
	}
	return value, err
}
