package issuekit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LockRankProjects locks the projects that deliveryrank.AffectedProjects finds for the seeds, and
// returns them. A link that commits before the locks are held can add a project, so it reads the
// projects again under the locks. It belongs in an opening (store.BeginInTurn): it gives no lock back
// before the transaction ends, also that of a project that a link took out meanwhile.
//
// It reads issues and links that the caller may not see, so each route that reaches it declares
// store.OwnerFindsMovedRankOrders.
func (s *Server) LockRankProjects(ctx context.Context, tx pgx.Tx, seeds []deliveryrank.Seed) (deliveryrank.Projects, error) {
	projects, err := deliveryrank.AffectedProjects(ctx, tx, seeds)
	if err != nil || len(projects.All) == 0 {
		return deliveryrank.Projects{}, err
	}
	for range ParentLockAttempts {
		owners := make([]store.Owner, len(projects.All))
		for index, project := range projects.All {
			owners[index] = store.ProjectOwner(project)
		}
		if err := store.LockOwners(ctx, tx, owners...); err != nil {
			return deliveryrank.Projects{}, err
		}
		held, err := deliveryrank.AffectedProjects(ctx, tx, seeds)
		if err != nil || slices.Equal(projects.All, held.All) {
			return held, err
		}
		projects = held
	}
	return deliveryrank.Projects{}, s.WriteConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects.All, "attempts", ParentLockAttempts)
}

// MovedRankOrders returns the projects whose order the writes joined to this transaction can move. The
// order of another project cannot move, and a new revision of it would tell its readers that an issue
// hidden from them changed. It answers ErrIssueStatePlanMoved for a project that the transaction does
// not hold.
func (joined *IssueWriteTransaction) MovedRankOrders(ctx context.Context, tx pgx.Tx) ([]string, error) {
	moved, err := movedRankOrders(ctx, tx, joined.RankSeeds)
	if err != nil {
		return nil, err
	}
	for _, project := range moved {
		if !slices.Contains(joined.RankProjects, project) {
			return nil, ErrIssueStatePlanMoved
		}
	}
	return moved, nil
}

func movedRankOrders(ctx context.Context, tx pgx.Tx, seeds []deliveryrank.Seed) ([]string, error) {
	if !slices.ContainsFunc(seeds, func(seed deliveryrank.Seed) bool { return seed.Moves }) {
		return nil, nil
	}
	projects, err := deliveryrank.AffectedProjects(ctx, tx, seeds)
	return projects.Moved, err
}

// QueueRankOrderChanges stages the projects whose delivery order the write can move. The commit
// raises the revision of each, and the publisher reads and publishes the orders after it.
func (s *Server) QueueRankOrderChanges(ledger *docs.Ledger, projects []string) error {
	if len(projects) == 0 {
		return nil
	}
	return ledger.Queue(func(batch *store.WriteBatch) error {
		batch.Queue("stage the delivery orders that the write can move", `
			insert into delivery_rank_order_wakes (project_key) select unnest($1::text[])
			on conflict do nothing`, projects)
		return nil
	})
}
