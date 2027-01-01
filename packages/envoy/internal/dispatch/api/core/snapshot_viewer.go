package core

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type viewerInSnapshot struct {
	viewer atomic.Pointer[model.Viewer]
	early  atomic.Bool
}

var errViewerBeforeItsSnapshot = errors.New("api: the caller's projects were asked for before the batch that reads them")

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
	lazy.snapshot.Store(&viewerInSnapshot{})
	return ctx, lazy
}

// Fill makes viewer what the request answers from now on.
func (lazy *LazyViewer) Fill(viewer model.Viewer) {
	if left := lazy.snapshot.Load(); left != nil {
		left.viewer.Store(&viewer)
	}
}

func (lazy *LazyViewer) AskedEarly() bool {
	left := lazy.snapshot.Load()
	return left != nil && left.early.Load()
}

// Release lets the request read its viewer itself again where no batch has filled it.
func (lazy *LazyViewer) Release() {
	if left := lazy.snapshot.Load(); left != nil && left.viewer.Load() == nil {
		lazy.snapshot.Store(nil)
	}
}

func (lazy *LazyViewer) ofSnapshot() (viewer model.Viewer, err error, left bool) {
	waits := lazy.snapshot.Load()
	if waits == nil {
		return model.Viewer{}, nil, false
	}
	if read := waits.viewer.Load(); read != nil {
		return *read, nil, true
	}
	waits.early.Store(true)
	return model.Viewer{Restricted: true}, errViewerBeforeItsSnapshot, true
}
