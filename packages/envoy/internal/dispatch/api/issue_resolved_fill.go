package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunIssueResolvedFill runs store.FillIssueResolved at boot in the background until the fill
// records itself done, its progress row is gone, or ctx ends, with no lease, as the fill of
// priority_members runs (runUnleasedFill says why none).
func RunIssueResolvedFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.IssueResolvedFill)
}

// RunIssueResolvedAncestorsFill backfills the nullable ancestry column using its own progress
// record, without a lease, as RunIssueResolvedFill does for the original projection.
func RunIssueResolvedAncestorsFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.IssueResolvedAncestorsFill)
}

// RunIssueResolvedValuesFill runs store.FillIssueResolvedValues, writer 4 of issue_resolved's
// copies of the list's order fields, at boot in the background with no lease, as
// RunIssueResolvedFill runs its fill, until the fill records itself done, its progress row is gone,
// or ctx ends. Until its row reads done, the priority orders and the grouped last-update orders of
// GET /api/v2/issues sort the filtered rows, testing the row in the statement that reads the page
// (issueResolvedValuesFilled).
func RunIssueResolvedValuesFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.IssueResolvedValuesFill)
}

// issueResolvedFilled answers whether a listing that names an `advances` key reads each row's
// repository, priority and component owner from issue_resolved (listingResolved): whether the fill
// of issue_resolved has recorded itself done (store.IssueResolvedFillDone) and the read is of the
// present. A read at a cut keeps the walk, since issue_resolved holds what each issue resolves now
// and no shadow gives it at a cut (asof). It reads the record as priorityMembersFilled reads
// priority_members' (fillRecordRead.done): once for a true answer it keeps for the life of the
// process, and again at most once a fillRecordReread after a false one, so a process started before
// the fill finished takes the resolved values within a second of the finish.
func (s *server) issueResolvedFilled(ctx context.Context) bool {
	return s.issueResolved.done(ctx, s.clock(), s.deps.Store.IssueResolvedFillDone,
		"dispatch: read whether the issue_resolved fill is finished; the listing walks each row's chain until a read answers")
}
