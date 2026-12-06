package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunIssueResolvedFill runs store.FillIssueResolved at boot in the background until the fill
// records itself done, its progress row is gone, or ctx ends, with no lease, as the fill of
// priority_members runs (runUnleasedFill says why none).
//
// It is the server's own work, so it marks ctx as such (store.WithSystemWork), as
// RunPriorityMembersFill does: the request store's statements under it run on the system pool
// whatever context its caller hands it (plan D3), so the fill reads every issue and writes every
// row of issue_resolved as the owner.
func RunIssueResolvedFill(ctx context.Context, database *store.Store) {
	runIssueResolvedFillOn(store.WithSystemWork(ctx), clock.Real(), database)
}

// runIssueResolvedFillOn is RunIssueResolvedFill with its retry wait on c, so a test can advance a
// fake clock without waiting wall time.
func runIssueResolvedFillOn(ctx context.Context, c clock.Clock, database *store.Store) {
	runUnleasedFill(ctx, c, leasedFill{
		fill:           database.FillIssueResolved,
		done:           database.IssueResolvedFillDone,
		retry:          unleasedFillRetry,
		gone:           store.ErrIssueResolvedProgressGone,
		table:          "issue_resolved_fill",
		failedLine:     "dispatch: the issue_resolved fill failed",
		doneFailedLine: "dispatch: reading whether the issue_resolved fill is finished failed",
		goneLine:       "dispatch: the issue_resolved fill has no progress row to record its place in, so this process will not try to fill again",
	})
}

// issueResolvedFilled answers whether a listing that names an `advances` key reads each row's
// repository, priority and component owner from issue_resolved (listingResolved): whether the fill
// of issue_resolved has recorded itself done (store.IssueResolvedFillDone) and the read is of the
// present. A read at a cut keeps the walk, since issue_resolved holds what each issue resolves now
// and no shadow gives it at a cut (asof). It reads the record as priorityMembersFilled reads
// priority_members' (fillRecordRead.done): once for a true answer it keeps for the life of the
// process, and again at most once a fillRecordReread after a false one, so a process started before
// the fill finished takes the resolved values within a second of the finish. The record is the
// deployment's machinery, read as the server's own work on the system store whatever viewer ctx
// carries. listingSource asks it only for a reader that sees every row (readsPriorityMembers):
// every other viewer keeps the walk whatever the record says.
func (s *server) issueResolvedFilled(ctx context.Context) bool {
	return s.issueResolved.done(ctx, s.clock(), s.deps.System.IssueResolvedFillDone,
		"dispatch: read whether the issue_resolved fill is finished; the listing walks each row's chain until a read answers")
}
