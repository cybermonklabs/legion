package daemon

import (
	"context"
	"sync"
)

type sharedGate struct {
	gate          func(ctx context.Context) error
	mu            sync.Mutex
	running, next *gateRun
	closed        bool
	runs          sync.WaitGroup
}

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

func (s *sharedGate) run(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return context.Canceled
	}
	r := s.next
	switch {
	case s.running == nil:
		r = newGateRun()
		s.running = r
		s.runs.Go(func() { s.runFrom(r) })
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
		r.cancel()
		if s.next == r {
			s.next = nil
		}
	}
	s.mu.Unlock()
	return context.Cause(ctx)
}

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

func (s *sharedGate) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.runs.Wait()
}
