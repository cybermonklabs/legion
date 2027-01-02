package plans

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func claimPlanCanBeCurrent(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var current bool
	err := q.QueryRow(ctx, claimPlanCanBeCurrentStatement, issue).Scan(&current)
	return current, err
}

var claimPlanCanBeCurrentStatement = `select ` + issuekit.ClaimPlanCurrentClause("$1")
