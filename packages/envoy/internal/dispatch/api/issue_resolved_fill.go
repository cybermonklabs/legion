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

func (s *server) issueResolvedFilled(ctx context.Context) bool {
	return s.issueResolved.done(ctx, s.clock(), s.deps.Store.IssueResolvedFillDone,
		"dispatch: read whether the issue_resolved fill is finished; the listing walks each row's chain until a read answers")
}
