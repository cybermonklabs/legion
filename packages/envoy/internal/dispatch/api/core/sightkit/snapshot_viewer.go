package sightkit

import (
	"errors"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type viewerInSnapshot struct {
	viewer atomic.Pointer[model.Viewer]
	early  atomic.Bool
}

var errViewerBeforeItsSnapshot = errors.New("api: the caller's projects were asked for before the batch that reads them")

// LeaveToSnapshot makes the viewer one that a batch of the request reads and fills in (Fill).
func (lazy *LazyViewer) LeaveToSnapshot() {
	lazy.snapshot.Store(&viewerInSnapshot{})
}

// Fill makes viewer what the request answers from now on.
func (lazy *LazyViewer) Fill(viewer model.Viewer) {
	if left := lazy.snapshot.Load(); left != nil {
		left.viewer.Store(&viewer)
	}
}

// AskedEarly says that the viewer was asked for before its batch had filled it in.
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

// OfSnapshot is the viewer of a request that left it to a batch; left is false for every other request. Before the batch
// has filled it in, it is one that reads no project, with an error.
func (lazy *LazyViewer) OfSnapshot() (viewer model.Viewer, err error, left bool) {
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
