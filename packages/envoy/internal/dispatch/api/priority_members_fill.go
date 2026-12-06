package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunPriorityMembersFill runs store.FillPriorityMembers at boot in the background until the fill
// records itself done, its progress row is gone, or ctx ends, with no lease (runUnleasedFill says
// why none).
//
// It is the server's own work, so it marks ctx as such (store.WithSystemWork): the request store's
// statements under it run on the system pool whatever context its caller hands it (plan D3), so
// the fill reads every issue and writes the whole projection as the owner.
func RunPriorityMembersFill(ctx context.Context, database *store.Store) {
	runPriorityMembersFillOn(store.WithSystemWork(ctx), clock.Real(), database)
}

// runPriorityMembersFillOn is RunPriorityMembersFill with its retry wait on c, so a test can
// advance a fake clock without waiting wall time.
func runPriorityMembersFillOn(ctx context.Context, c clock.Clock, database *store.Store) {
	runUnleasedFill(ctx, c, leasedFill{
		fill:           database.FillPriorityMembers,
		done:           database.PriorityMembersFillDone,
		retry:          unleasedFillRetry,
		gone:           store.ErrPriorityMembersProgressGone,
		table:          "priority_members_fill",
		failedLine:     "dispatch: the priority_members fill failed",
		doneFailedLine: "dispatch: reading whether the priority_members fill is finished failed",
		goneLine:       "dispatch: the priority_members fill has no progress row to record its place in, so this process will not try to fill again",
	})
}
