package sandbox

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func TestARequestWhoseContextEndsOnceItsFrameIsDeliveredKeepsTheConnection(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	first := g.spawn(spec)
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	var armed atomic.Bool
	scripted := g.scriptedStartLauncherOver(spec.Claim, 1, func(shimwire.LauncherStart) *shimwire.LauncherStartResult { return nil },
		func(conn net.Conn) net.Conn {
			return &endsAfterWrite{Conn: conn, after: func() {
				if armed.CompareAndSwap(true, false) {
					cancel()
				}
			}}
		})
	g.eventually("the runtime to hold the scripted launcher's first state", func() bool {
		_, ready := g.r.launchers.State(spec.Claim, first.Sandbox.PodUID)
		return ready
	})

	armed.Store(true)
	_, _, err := g.r.launchers.RequestSession(ctx, scripted.session, shimwire.LauncherStart{ID: "start-2", Generation: 2}, "start-2")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the Start's request = %v, want its context's end while it waits for the answer", err)
	}
	if start := scripted.start(t, 2); start.Generation != 2 {
		t.Fatalf("Start = generation %d, want generation 2", start.Generation)
	}

	answer, _, err := g.r.launchers.RequestSession(g.ctx, scripted.session, shimwire.LauncherStop{ID: "stop-2", Generation: 2}, "stop-2")
	if err != nil {
		t.Fatalf("the Stop after the delivered Start = %v, want it delivered on the same connection", err)
	}
	if result, ok := answer.(shimwire.LauncherStopResult); !ok || !result.OK {
		t.Fatalf("the Stop's answer = %+v, want OK", answer)
	}
	if stop := scripted.stop(t, 2); stop.Generation != 2 {
		t.Fatalf("Stop = generation %d, want generation 2", stop.Generation)
	}
}

type endsAfterWrite struct {
	net.Conn
	after func()
}

func (c *endsAfterWrite) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.after()
	return n, err
}
