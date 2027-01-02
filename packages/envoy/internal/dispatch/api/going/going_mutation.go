package going

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func withGoingMutation(ctx context.Context, m *core.GoingRouteMutation) context.Context {
	if m == nil {
		return ctx
	}
	return context.WithValue(ctx, core.GoingMutationKey{}, m)
}
