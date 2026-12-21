package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// approvedVerificationBranches is intake.DispatchArtifact.VerificationBranches of a person's
// approval of version of document artifact on issue key: that version's checks while the issue's
// plan in force has a task that does not merge by itself and role, asked only then, names the
// document the issue's Verification document; nil for every other approval.
func approvedVerificationBranches(ctx context.Context, pool store.TxPool, records record.Store, client dispatch.Client,
	key, artifact string, version int, role func() (string, error)) ([]stepplan.CheckBranches, error) {
	var nonMerging bool
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err == nil && stored != nil {
			nonMerging = len(stepplan.Merging(stored.Blocks())) < len(stored.Tasks)
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the plan in force of %s: %w", key, err)
	}
	if !nonMerging {
		return nil, nil
	}
	if part, err := role(); err != nil || part != dispatch.ArtifactRoleVerification {
		return nil, err
	}
	return intake.ReadVerificationBranches(ctx, client, key, artifact, version)
}
