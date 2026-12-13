package daemon

import (
	"context"
	"sync"
)

// sharedGate shares runs of a per-launch check across launches that ask concurrently: one run of
// gate for every launch that asked while the run before it was in flight. A launch's answer still
// comes from a run that began after it asked, so nothing an earlier run answered stands in for a
// later launch's; but launches that ask at once, as every claim does on the boot that relaunches
// them all, wait together for the one run that starts once the run in flight ends, rather than
// each start a run of its own. So they start two runs between them at most, the one in flight and
// the next, however many they are.
//
// The daemon has two uses, both under a pane user: the boot gate as each launch runs it again
// before its pane starts (prepareTmux's launchGate: the overlays' check of every role under each
// overlay's run op, then the load probe under launchProbeBound), and the boot probe of the pane
// user where the boot's own proved nothing (launchProbe.runs: self-test and can-read, each under
// paneUserProbe.opBound, until a run answers with no fault, finishes and reads the self-test
// helper's /proc entry).
//
// A run is no one launch's: it runs on a context of its own, so a launch that gives up (its own
// ctx ended) ends no run another launch waits on, and the run ends once every launch waiting on
// it has given up, so a run nobody waits on holds no helper of the pane user's. Each gate holds
// its own runs to its own bounds, whatever launch asked. Every launch that waited on a run
// answers that run's error.
type sharedGate struct {
	gate func(ctx context.Context) error
	mu   sync.Mutex
	// running is the run in flight, nil for none, and next the run that starts once running
	// ends, which every launch that asked while running was in flight waits on: nil until one
	// asks.
	running, next *gateRun
}

// gateRun is one run of the gate: the launches waiting on it, and its answer once done closes.
type gateRun struct {
	ctx     context.Context
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	err     error
}

func newGateRun() *gateRun {
	ctx, cancel := context.WithCancel(context.Background())
	return &gateRun{ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

// run answers the error of the first run of the gate that starts after the call, starting it
// where no run is in flight, or ctx's cause where ctx ends first.
func (s *sharedGate) run(ctx context.Context) error {
	s.mu.Lock()
	r := s.next
	switch {
	case s.running == nil:
		r = newGateRun()
		s.running = r
		go s.runFrom(r)
	case r == nil:
		r = newGateRun()
		s.next = r
	}
	r.waiters++
	s.mu.Unlock()
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
	}
	s.mu.Lock()
	r.waiters--
	if r.waiters == 0 {
		// A run nobody waits on ends, and one not yet started never starts.
		r.cancel()
		if s.next == r {
			s.next = nil
		}
	}
	s.mu.Unlock()
	return context.Cause(ctx)
}

// runFrom runs r, and then each run that launches asked for while the one before it ran, until
// none is due.
func (s *sharedGate) runFrom(r *gateRun) {
	for r != nil {
		r.err = s.gate(r.ctx)
		r.cancel()
		close(r.done)
		s.mu.Lock()
		r, s.running, s.next = s.next, s.next, nil
		s.mu.Unlock()
	}
}
