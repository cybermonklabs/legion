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
// statements under it run on the system pool whatever context its caller hands it, so
// the fill reads every issue and writes the whole projection as the owner.
func RunPriorityMembersFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(store.WithSystemWork(ctx), clock.Real(), database, &store.PriorityMembersFill)
}

// RunPriorityMembersFieldsFill runs store.FillPriorityMembersFields at boot in the background, as
// RunPriorityMembersFill runs the fill of the membership and for its reasons, until the fill of the
// fields priority_members stores records itself done in `priority_members_fields_fill`
// (migration 20261206010102), its progress row is gone, or ctx ends.
// It marks ctx as the server's own work, as RunPriorityMembersFill does, so the fill uses the system pool.
func RunPriorityMembersFieldsFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(store.WithSystemWork(ctx), clock.Real(), database, &store.PriorityMembersFieldsFill)
}

// RunPriorityMembersOrderFill runs store.FillPriorityMembersOrder at boot in the background, as
// RunPriorityMembersFill runs the fill of the membership and for its reasons, until the fill of the
// rank and the creation time priority_members stores records itself done in
// `priority_members_order_fill` (migration 20261206095644), its progress row is gone, or ctx ends.
// It marks ctx as the server's own work, as RunPriorityMembersFill does, so the fill uses the system pool.
func RunPriorityMembersOrderFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(store.WithSystemWork(ctx), clock.Real(), database, &store.PriorityMembersOrderFill)
}
