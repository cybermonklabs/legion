package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// giveRootPlan writes the plan of root's generation that completes its design (record.ReadDesigned):
// the project's default steps as one task, serving no block. It names no giver, so no first step
// passes it over as an earlier owner's.
func giveRootPlan(ctx context.Context, tx pgx.Tx, records record.Store, root record.Issue) error {
	return putServingPlan(ctx, tx, records, root, nil)
}
