package sandbox

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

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
		_, ready := g.r.launchers.state(spec.Claim, first.Sandbox.PodUID)
		return ready
	})

	armed.Store(true)
	_, _, err := g.r.launchers.requestSession(ctx, scripted.session, shimwire.LauncherStart{ID: "start-2", Generation: 2}, "start-2")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the Start's request = %v, want its context's end while it waits for the answer", err)
	}
	if start := scripted.start(t, 2); start.Generation != 2 {
		t.Fatalf("Start = generation %d, want generation 2", start.Generation)
	}

	answer, _, err := g.r.launchers.requestSession(g.ctx, scripted.session, shimwire.LauncherStop{ID: "stop-2", Generation: 2}, "stop-2")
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

func TestARequestCancelledWhileItsFrameIsUntakenEndsWithTheCancel(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)
	began := time.Now()
	_, _, err := launchers.requestSession(ctx, session, shimwire.LauncherStart{ID: "start-1", Generation: 1}, "start-1")
	took := time.Since(began)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the request cancelled while the launcher took none of its frame = %v, want the cancel and the cut write's timeout", err)
	}
	if bound := apiTimeout / 3; took >= bound {
		t.Fatalf("the request cancelled after 50ms ended after %s, want it cut at the cancel, well before %s (apiTimeout is %s)", took, bound, apiTimeout)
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
