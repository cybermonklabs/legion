package main

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

type heldRestartRead struct {
	reached, open chan struct{}
	reachOnce     sync.Once
	openOnce      sync.Once
	reads, sent   atomic.Int32
}

func inRestartAtFloor() bool {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.Contains(strings.ToLower(frame.Function), "restartatfloor") {
			return true
		}
		if !more {
			return false
		}
	}
}

func (h *heldRestartRead) release(t *testing.T, why string) {
	t.Helper()
	h.openOnce.Do(func() {
		t.Logf("control: the restart's read of the consumer goes on, because %s", why)
		close(h.open)
	})
}

func stopRestarts(t *testing.T, c *causeCase) (let func()) {
	t.Helper()
	permits := c.a.relays.restarts
	for range cap(permits) {
		select {
		case permits <- struct{}{}:
		case <-testwait.Context(t).Done():
			t.Fatal("control set-up: a restart kept its permit")
		}
	}
	return func() {
		for range cap(permits) {
			<-permits
		}
	}
}

func holdRestartRead(t *testing.T, c *causeCase, s *causeSession, let func()) *heldRestartRead {
	t.Helper()
	h := &heldRestartRead{reached: make(chan struct{}), open: make(chan struct{})}
	bound := testwait.Context(t)
	c.a.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
		if consumer != s.consumer || !inRestartAtFloor() {
			return nil
		}
		h.reads.Add(1)
		h.reachOnce.Do(func() { close(h.reached) })
		select {
		case <-h.open:
			h.sent.Add(1)
		case <-bound.Done():
		}
		return nil
	})
	t.Cleanup(func() { c.a.deps.consumers.consumers.SetInfoFault(nil) })
	let()
	testwait.Receive(t, "control set-up: the relay's restart to reach its read of the consumer", h.reached)
	info, err := c.a.consumers.Info(testwait.Context(t), s.id)
	if err != nil || info.NumWaiting != 0 {
		t.Fatalf("control set-up: the consumer while the restart's read is held is %+v, %v; want it with no pull waiting", info, err)
	}
	t.Logf("control: the restart's read of %s is held, and no pull waits", s.consumer)
	return h
}
