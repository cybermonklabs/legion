package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RunPriorityMembersFill runs store.FillPriorityMembers at boot in the background until the fill
// records itself done, its progress row is gone, or ctx ends, with no lease (runUnleasedFill says
// why none).
func RunPriorityMembersFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersFill)
}

// RunPriorityMembersFieldsFill runs store.FillPriorityMembersFields at boot in the background, as
// RunPriorityMembersFill runs the fill of the membership and for its reasons, until the fill of the
// fields priority_members stores records itself done in `priority_members_fields_fill`
// (migration 20261206010102), its progress row is gone, or ctx ends.
func RunPriorityMembersFieldsFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersFieldsFill)
}

// RunPriorityMembersOrderFill runs store.FillPriorityMembersOrder at boot in the background, as
// RunPriorityMembersFill runs the fill of the membership and for its reasons, until the fill of the
// rank and the creation time priority_members stores records itself done in
// `priority_members_order_fill` (migration 20261206095644), its progress row is gone, or ctx ends.
func RunPriorityMembersOrderFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersOrderFill)
}

// RunPriorityMembersInheritedViaFill runs store.FillPriorityMembersInheritedVia at boot in the
// background, as RunPriorityMembersFill runs the fill of the membership and for its reasons, until
// the fill of the projects priority_members' rows inherit through records itself done in
// `priority_members_inherited_via_fill` (migration 20261216054451), its progress row is gone, or
// ctx ends.
func RunPriorityMembersInheritedViaFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersInheritedViaFill)
}
