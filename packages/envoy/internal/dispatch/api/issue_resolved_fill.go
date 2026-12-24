package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RunIssueResolvedFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.IssueResolvedFill)
}

func (s *server) issueResolvedFilled(ctx context.Context) bool {
	return s.issueResolved.done(ctx, s.clock(), s.deps.Store.IssueResolvedFillDone,
		"dispatch: read whether the issue_resolved fill is finished; the listing walks each row's chain until a read answers")
}
