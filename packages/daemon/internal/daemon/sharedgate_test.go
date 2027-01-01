package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestACloseOfASharedGateWaitsForItsRunAndStartsNoOther(t *testing.T) {
	t.Parallel()
	var runs atomic.Int64
	started, release := make(chan struct{}), make(chan struct{})
	gate := sharedGate{gate: func(context.Context) error {
		runs.Add(1)
		close(started)
		<-release
		return nil
	}}
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() { left <- gate.run(ctx) }()
	testwait.Receive(t, "the run to start", started)
	leave()
	testwait.Receive(t, "the caller to leave", left)
	closed := make(chan struct{})
	go func() {
		gate.close()
		close(closed)
	}()
	testwait.Eventually(t, "the gate to take no more callers", func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.closed
	})
	if err := gate.run(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("a caller after the close got %v, want %v", err, context.Canceled)
	}
	select {
	case <-closed:
		t.Error("the close ended while a run still went on")
	default:
	}
	close(release)
	testwait.Receive(t, "the close to end with the run", closed)
	if got := runs.Load(); got != 1 {
		t.Errorf("%d runs, want the one from before the close", got)
	}
}
