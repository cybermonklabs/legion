//go:build memory

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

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
	env     []string
	during  func(*memoryServer) error
	kill    bool

	// The ordering test observes the actual launch and closing read and can hold the idle read.
	onLaunch   func(*memoryServer)
	beforeIdle <-chan struct{}
	onClose    func()

	server *memoryServer
	done   chan struct{}
	joined bool
	peak   int64
	err    error
}

// measureWindow holds the lease until the closing reading and the log check have both run. A
// failure in a test-goroutine operation also releases the lease before the test's cleanup runs.
func (p *memoryServer) measureWindow(kind memoryWindowKind, during func() error, onClose func()) (peak int64, err error) {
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
		return p.tryLiveHeapAboveIdle(during, onClose)
	}
	return p.tryPeakAboveIdle(during, onClose)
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
		env := w.env
		if w.kind == liveHeapWindow {
			env = slices.Concat(env, liveHeapServerEnv)
		}
		w.server = w.harness.launch(g.t, env...)
		if w.onLaunch != nil {
			w.onLaunch(w.server)
		}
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
	if w.err = w.server.awaitReady(t, w.beforeIdle); w.err != nil {
		return
	}
	w.peak, w.err = w.server.measureWindow(w.kind, func() error { return w.during(w.server) }, w.onClose)
}

func (g *memoryWindowGroup) join(w *memoryWindow) {
	g.t.Helper()
	testwait.Returns(g.t, "the "+w.name+" window to close and its server to exit", func() { <-w.done })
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

// TestAtOnceClosesEachWindowWhenItsOwnRequestReturns checks ordering rather than the size of any
// reading. Live-heap windows close via a collection, so the test needs no /proc/PID/clear_refs.
func TestAtOnceClosesEachWindowWhenItsOwnRequestReturns(t *testing.T) {
	t.Parallel()
	dbs := [4]*memoryHarness{newMemoryHarness(t), newMemoryHarness(t), newMemoryHarness(t), newMemoryHarness(t)}
	dispatchSlots.reserve(t, 3)

	var enteredAt, returnedAt, closedAt [3]time.Time
	entered := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	firstClosed := make(chan struct{})
	thirdAnswered := make(chan error, 1)
	finishThird := make(chan struct{})
	var launches [3]memoryProcessLaunch
	var windows [3]*memoryWindow
	for i := range windows {
		windows[i] = &memoryWindow{
			name: fmt.Sprintf("window %d", i+1), harness: dbs[i], kind: liveHeapWindow,
			onLaunch: func(p *memoryServer) { launches[i] = recordMemoryProcessLaunch(t, p) },
			onClose: func() {
				closedAt[i] = time.Now()
				if i == 0 {
					close(firstClosed)
				}
			},
			during: func(p *memoryServer) error {
				enteredAt[i] = time.Now()
				if i < 2 {
					close(entered[i])
					if err := waitForWindowGate(p, "the other window to enter", entered[1-i]); err != nil {
						return err
					}
				}
				if i == 1 {
					if err := waitForWindowGate(p, "the first window's closing reading", firstClosed); err != nil {
						return err
					}
				}
				err := p.tryGet("/healthz")
				if i == 2 {
					thirdAnswered <- err
					if err == nil {
						err = waitForWindowGate(p, "the third window's operation to finish", finishThird)
					}
				}
				returnedAt[i] = time.Now()
				return err
			},
		}
	}
	group := atOnce(t)
	group.start(windows[:]...)
	if err := testwait.Receive(t, "the third window's /healthz answer", thirdAnswered); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	testwait.Receive(t, "500 ms after the third window's request answered", timer.C)
	thirdReleasedAt := time.Now()
	close(finishThird)
	group.wait()

	firstIdleAt := windows[0].server.idleAt
	for i, w := range windows {
		if w.server.idleAt.Before(firstIdleAt) {
			firstIdleAt = w.server.idleAt
		}
		checkMemoryIdlePID(t, w, launches[i])
	}
	for i, launch := range launches {
		if !launch.observedAt.Before(firstIdleAt) {
			t.Errorf("window %d launched pid %d at tick %d, observed at %s after the first idle at %s", i+1, launch.pid, launch.ticks, launch.observedAt, firstIdleAt)
		}
	}
	if enteredAt[0].After(returnedAt[1]) || enteredAt[1].After(returnedAt[0]) {
		t.Error("the first two windows did not both enter before either returned")
	}
	if closedAt[0].IsZero() || !closedAt[0].Before(returnedAt[1]) {
		t.Error("the first closing reading was not taken before the second request returned")
	}
	if closedAt[2].IsZero() || closedAt[2].Before(thirdReleasedAt) || closedAt[2].Before(returnedAt[2]) {
		t.Error("the third window closed before its operation returned after the gate was released")
	}

	t.Run("snapshot starts before the held window reads idle", func(t *testing.T) {
		gate := make(chan struct{})
		heldClosed := make(chan struct{})
		var heldLaunch memoryProcessLaunch
		var returned, closed time.Time
		held := &memoryWindow{
			name: "held window", harness: dbs[3], kind: liveHeapWindow, beforeIdle: gate,
			onLaunch: func(p *memoryServer) { heldLaunch = recordMemoryProcessLaunch(t, p) },
			onClose: func() {
				closed = time.Now()
				close(heldClosed)
			},
			during: func(p *memoryServer) error {
				err := p.tryGet("/healthz")
				returned = time.Now()
				return err
			},
		}
		group := atOnce(t)
		group.start(held)
		seed := seededMemoryTemplate(t)
		snapshot := memorySnapshot(t, memorySnapshotRunKey(t), &seed, func(t *testing.T, h *memoryHarness) memoryProcessLaunch {
			builder := h.launch(t)
			launch := recordMemoryProcessLaunch(t, builder)
			if err := builder.awaitReady(t, nil); err != nil {
				t.Fatal(err)
			}
			builder.stop(t)
			return launch
		})
		_, builderLaunch := snapshot.open(t)
		close(gate)
		testwait.Receive(t, "the held window's closing reading before joining it", heldClosed)
		group.waitFor(held)
		checkMemoryIdlePID(t, held, heldLaunch)
		if builderLaunch.observedAt.Before(heldLaunch.observedAt) || !builderLaunch.observedAt.Before(held.server.idleAt) {
			t.Errorf("snapshot builder pid %d (tick %d) launched outside the interval between the held window's launch and its idle read", builderLaunch.pid, builderLaunch.ticks)
		}
		if closed.IsZero() || closed.Before(returned) {
			t.Error("the held window did not take its closing reading after its operation returned")
		}
	})
}

func waitForWindowGate(p *memoryServer, what string, gate <-chan struct{}) error {
	select {
	case <-gate:
		return nil
	case <-p.waitCtx.Done():
		return fmt.Errorf("wait for %s: %w", what, p.waitCtx.Err())
	}
}

type memoryProcessLaunch struct {
	pid        int
	ticks      uint64
	observedAt time.Time
}

func recordMemoryProcessLaunch(t *testing.T, p *memoryServer) memoryProcessLaunch {
	t.Helper()
	path := fmt.Sprintf("/proc/%d/stat", p.pid)
	stat, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The command name can contain spaces and parentheses. The next field is field 3.
	i := bytes.LastIndexByte(stat, ')')
	fields := bytes.Fields(stat[i+1:])
	if i < 0 || len(fields) <= 19 {
		t.Fatalf("%s has no start time (field 22): %s", path, stat)
	}
	ticks, err := strconv.ParseUint(string(fields[19]), 10, 64)
	if err != nil {
		t.Fatalf("%s start time: %v", path, err)
	}
	// The stat read proves the process already exists. The monotonic observation resolves
	// the order even for a launch and a VmRSS read in the same kernel clock tick.
	return memoryProcessLaunch{pid: p.pid, ticks: ticks, observedAt: time.Now()}
}

func checkMemoryIdlePID(t *testing.T, w *memoryWindow, launch memoryProcessLaunch) {
	t.Helper()
	t.Logf("%s: pid %d started at tick %d; idle read from pid %d at %s", w.name, launch.pid, launch.ticks, w.server.idlePID, w.server.idleAt)
	if w.server.idlePID != launch.pid || w.server.idleAt.IsZero() {
		t.Errorf("%s read idle from pid %d, want its own pid %d", w.name, w.server.idlePID, launch.pid)
	}
}
