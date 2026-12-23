package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RunPriorityMembersFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersFill)
}

func RunPriorityMembersFieldsFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersFieldsFill)
}

func RunPriorityMembersOrderFill(ctx context.Context, database *store.Store) {
	runUnleasedFill(ctx, clock.Real(), database, &store.PriorityMembersOrderFill)
}
