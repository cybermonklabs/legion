package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// LeaveViewerToSnapshot is ctx for a route that reads what its caller sees in the batch of its own rows, which fills the
// viewer it answers (Fill). Whoever asks ctx, or the context it came from, for the viewer before that gets one that reads
// no project, and an error where the function has one to give; AskedEarly then says so.
func LeaveViewerToSnapshot(ctx context.Context, caller model.Actor) (context.Context, *LazyViewer) {
	ctx = WithRequestViewer(ctx, caller)
	lazy, _ := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if lazy.Read.Load() {
		lazy = &LazyViewer{Caller: caller}
		ctx = context.WithValue(ctx, RequestViewerKey{}, lazy)
	}
	lazy.LeaveToSnapshot()
	return ctx, lazy
}
