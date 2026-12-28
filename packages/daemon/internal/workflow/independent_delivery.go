package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// IndependentPassesOwedAtDelivery reads the independent passes still required for a recorded merge.
func IndependentPassesOwedAtDelivery(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, renames ghrepo.Renames) ([]record.IndependentPassRequirement, error) {
	return record.IndependentPassesOwedAtDelivery(ctx, tx, records, issue, renames)
}

func independentPassesOwedForPlan(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, plan *record.StoredPlan, renames ghrepo.Renames) ([]record.IndependentPassRequirement, error) {
	return record.IndependentPassesOwedForPlan(ctx, tx, records, issue, plan, renames)
}
