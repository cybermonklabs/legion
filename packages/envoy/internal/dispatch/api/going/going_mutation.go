package going

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

func withGoingMutation(ctx context.Context, m *core.GoingRouteMutation) context.Context {
	if m == nil {
		return ctx
	}
	return asking.WithUndo(context.WithValue(ctx, core.GoingMutationKey{}, m), m.UndoFollower())
}
