package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func LockPlanHolder(ctx context.Context, tx pgx.Tx, issue string) (elsewhere bool, err error) {
	for locked := issue; ; elsewhere = true {
		held, err := ReadTaskPlanHolder(ctx, tx, issue)
		if err != nil || !held.Recorded || held.TeamIssue == locked {
			return elsewhere, err
		}
		if err := store.LockOwners(ctx, tx, store.IssueOwner(issue), store.IssueOwner(held.TeamIssue)); err != nil {
			return false, err
		}
		locked = held.TeamIssue
	}
}
