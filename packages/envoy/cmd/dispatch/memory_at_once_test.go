//go:build memory

package main

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

type memoryWindowKind uint8

const (
	residentPeakWindow memoryWindowKind = iota
	liveHeapWindow
)

// memoryWindow owns one server on one clone. Its operation includes any settlement wait that
// belongs to the reading. The caller reads peak and anything the operation wrote only after join.
type memoryWindow struct {
	name    string
	harness *memoryHarness
	kind    memoryWindowKind
	during  func(*memoryServer) error
	kill    bool

	server *memoryServer
	done   chan struct{}
	joined bool
	peak   int64
	err    error
}

// measureWindow holds the block-index loop's leases until the closing reading and the log check
// have both run. A failure in a test-goroutine operation also releases them before the test's
// cleanup runs.
func (p *memoryServer) measureWindow(kind memoryWindowKind, during func() error) (peak int64, err error) {
	release, err := p.holdBlockIndexLease()
	if err != nil {
		return 0, err
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	if kind == liveHeapWindow {
		return p.tryLiveHeapAboveIdle(during)
	}
	return p.tryPeakAboveIdle(during)
}

type memoryWindowGroup struct {
	t       *testing.T
	windows []*memoryWindow
}

func atOnce(t *testing.T) *memoryWindowGroup { return &memoryWindowGroup{t: t} }

// start launches every process before any worker waits for readiness. The test goroutine is
// then free to build the next snapshot while these windows run.
func (g *memoryWindowGroup) start(windows ...*memoryWindow) {
	g.t.Helper()
	for _, w := range windows {
		var env []string
		if w.kind == liveHeapWindow {
			env = liveHeapServerEnv
		}
		w.server = w.harness.launch(g.t, env...)
		w.done = make(chan struct{})
	}
	g.windows = append(g.windows, windows...)
	for _, w := range windows {
		// On a fatal test error, cancellation ends the worker's requests. Join before the
		// earlier cleanups stop the process or close the database its lease belongs to.
		g.t.Cleanup(func() {
			if !w.joined {
				testwait.Receive(g.t, "the "+w.name+" window to end during cleanup", w.done)
			}
		})
		go w.run(g.t)
	}
}

func (w *memoryWindow) run(t *testing.T) {
	defer close(w.done)
	defer func() {
		if err := w.server.tryEnd(t, w.kill); err != nil {
			w.err = errors.Join(w.err, err)
		}
	}()
	if w.err = w.server.awaitReady(t); w.err != nil {
		return
	}
	w.peak, w.err = w.server.measureWindow(w.kind, func() error { return w.during(w.server) })
}

func (g *memoryWindowGroup) join(w *memoryWindow) {
	g.t.Helper()
	testwait.Receive(g.t, "the "+w.name+" window to close and its server to exit", w.done)
	w.joined = true
}

// waitFor joins one window so a caller can reuse its database without waiting for its peers.
func (g *memoryWindowGroup) waitFor(w *memoryWindow) {
	g.t.Helper()
	if w.joined {
		return
	}
	g.join(w)
	if w.err != nil {
		reportMemoryWindowError(g.t, w.name, w.err)
		g.t.FailNow()
	}
}

// wait joins all windows still running before reporting any of their errors.
func (g *memoryWindowGroup) wait() {
	g.t.Helper()
	var failed bool
	for _, w := range g.windows {
		if !w.joined {
			g.join(w)
		}
	}
	for _, w := range g.windows {
		if w.err != nil {
			reportMemoryWindowError(g.t, w.name, w.err)
			failed = true
		}
	}
	if failed {
		g.t.FailNow()
	}
}
