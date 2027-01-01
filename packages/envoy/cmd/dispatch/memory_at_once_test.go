//go:build memory && testhooks

package main

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type memoryWindowKind uint8

const (
	residentPeakWindow memoryWindowKind = iota
	liveHeapWindow
)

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
	trace := w.server.trace
	var requestStart, requestEnd time.Time
	w.peak, w.err = w.server.measureWindow(w.kind, func() error {
		if trace != nil {
			requestStart = time.Now()
		}
		err := w.during(w.server)
		if trace != nil {
			requestEnd = time.Now()
		}
		return err
	})
	if trace != nil {
		trace.record(fmt.Sprintf("pid=%d %s request", w.server.pid, w.name), requestStart, requestEnd)
	}
}

func (g *memoryWindowGroup) join(w *memoryWindow) {
	g.t.Helper()
	testwait.Receive(g.t, "the "+w.name+" window to close and its server to exit", w.done)
	w.joined = true
}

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
