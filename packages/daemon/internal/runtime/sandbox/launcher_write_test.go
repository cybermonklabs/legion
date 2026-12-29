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

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

func TestLauncherStopWaitForTheWriterHonorsItsDeadline(t *testing.T) {
	t.Parallel()
	launchers, session, _, blocking := newLauncherWritePeer(t)

	first, cancelFirst := context.WithCancel(t.Context())
	defer cancelFirst()
	go func() {
		_, _, _ = launchers.requestSession(first, session, shimwire.LauncherStart{ID: "start-1", Generation: 1}, "start-1")
	}()
	select {
	case <-blocking.began:
	case <-time.After(time.Second):
		t.Fatal("the first request did not reach the connected launcher's blocked wire")
	}

	stopping, cancelStop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelStop()
	stopped := make(chan error, 1)
	go func() {
		stopped <- launchers.stop(stopping, workerToken, "pod", shimwire.LauncherStop{ID: "stop-1", Generation: 1})
	}()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the STOP waiting for the blocked writer returned %v, want its deadline", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the STOP did not return by its deadline while a different frame still held the writer")
	}
}

type firstLauncherWrite struct {
	net.Conn
	began chan struct{}
	once  atomic.Bool
}

func (c *firstLauncherWrite) Write(b []byte) (int, error) {
	if c.once.CompareAndSwap(false, true) {
		close(c.began)
	}
	return c.Conn.Write(b)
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

func newLauncherWritePeer(t *testing.T) (*launchers, *launcherSession, net.Conn, *firstLauncherWrite) {
	t.Helper()
	registry := testLaunchers()
	session := registry.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	if err := peer.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	blocking := &firstLauncherWrite{Conn: server, began: make(chan struct{})}
	go session.ServeLauncher(blocking, bufio.NewReader(blocking), shimwire.NewWriter(blocking))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.ready:
	case <-time.After(time.Second):
		t.Fatal("the launcher did not record the worker state before the write barrier")
	}
	return registry, session, peer, blocking
}

func TestProjectStopCertifiesOnlyCancellationBeforeTheFrame(t *testing.T) {
	t.Parallel()
	t.Run("deadline while another write holds the launcher", func(t *testing.T) {
		launchers, session, peer, blocking := newLauncherWritePeer(t)
		first, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		go func() {
			_, _, _ = launchers.requestSession(first, session, shimwire.LauncherStart{ID: "start-1", Generation: 1}, "start-1")
		}()
		select {
		case <-blocking.began:
		case <-time.After(time.Second):
			t.Fatal("the first write did not reach the launcher transport")
		}
		stopping, cancelStop := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancelStop()
		stopped := make(chan error, 1)
		var checked atomic.Bool
		go func() {
			stopped <- launchers.stopChecked(stopping, workerToken, "pod", shimwire.LauncherStop{ID: "expired-stop", Generation: 1}, func(context.Context) error {
				checked.Store(true)
				return nil
			})
		}()
		select {
		case err := <-stopped:
			if !errors.Is(err, runtime.ErrProjectStopNotSent) || !errors.Is(err, context.DeadlineExceeded) || checked.Load() {
				t.Fatalf("STOP while the writer was held = %v, final owner checked %t, want the pre-frame deadline", err, checked.Load())
			}
		case <-time.After(time.Second):
			t.Fatal("the exact STOP did not return by its deadline while the writer was held")
		}

		reader := shimwire.NewReader(bufio.NewReader(peer))
		frame := readLauncherWrite(t, reader)
		if start, ok := frame.(shimwire.LauncherStart); !ok || start.ID != "start-1" {
			t.Fatalf("the held write was %+v, want the original start", frame)
		}
		writer := shimwire.NewWriter(peer)
		if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: "start-1", OK: true, RunningGeneration: 1}); err != nil {
			t.Fatal(err)
		}
		follow := make(chan error, 1)
		go func() {
			follow <- launchers.stopChecked(t.Context(), workerToken, "pod", shimwire.LauncherStop{ID: "next-stop", Generation: 1}, func(context.Context) error {
				checked.Store(true)
				return nil
			})
		}()
		frame = readLauncherWrite(t, reader)
		if stop, ok := frame.(shimwire.LauncherStop); !ok || stop.ID != "next-stop" || stop.Generation != 1 || !checked.Load() {
			t.Fatalf("wire after the timed-out STOP = %+v, final owner checked %t, want only the new exact STOP", frame, checked.Load())
		}
		if err := writer.WriteFrame(shimwire.LauncherStopResult{ID: "next-stop", OK: true}); err != nil {
			t.Fatal(err)
		}
		if err := launcherStopAnswer(t, follow); err != nil {
			t.Fatalf("the next exact STOP on the original connection failed: %v", err)
		}
	})
	t.Run("caller cancellation after the launcher receives STOP", func(t *testing.T) {
		launchers, _, peer, _ := newLauncherWritePeer(t)
		stopping, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan error, 1)
		go func() {
			stopped <- launchers.stopChecked(stopping, workerToken, "pod", shimwire.LauncherStop{ID: "received-stop", Generation: 1}, func(context.Context) error {
				return nil
			})
		}()
		frame := readLauncherWrite(t, shimwire.NewReader(bufio.NewReader(peer)))
		if stop, ok := frame.(shimwire.LauncherStop); !ok || stop.ID != "received-stop" || stop.Generation != 1 {
			t.Fatalf("launcher received %+v, want the selected STOP", frame)
		}
		cancel()
		if err := launcherStopAnswer(t, stopped); !errors.Is(err, context.Canceled) || errors.Is(err, runtime.ErrProjectStopNotSent) {
			t.Fatalf("STOP with a lost reply = %v, want cancellation with uncertain delivery", err)
		}
	})
}

func TestExactProjectStopFrameBoundary(t *testing.T) {
	t.Parallel()
	t.Run("a sealed writer never emits the original STOP", func(t *testing.T) {
		launchers, _, peer, _ := newLauncherWritePeer(t)
		frame := &runtime.ProjectStopFrame{}
		ctx := runtime.TrackProjectStopFrame(t.Context(), frame)
		checked, unblock := make(chan struct{}), make(chan struct{}, 1)
		defer func() {
			select {
			case unblock <- struct{}{}:
			default:
			}
		}()
		stopped := make(chan error, 1)
		go func() {
			stopped <- launchers.stopChecked(ctx, workerToken, "pod", shimwire.LauncherStop{ID: "sealed-stop", Generation: 1}, func(context.Context) error {
				close(checked)
				<-unblock
				return nil
			})
		}()
		select {
		case <-checked:
		case <-time.After(time.Second):
			t.Fatal("the exact STOP never reached the owner check under its writer gate")
		}
		if !frame.Prevent() {
			t.Fatal("the checked STOP could not be sealed while still before the frame")
		}
		unblock <- struct{}{}
		if err := launcherStopAnswer(t, stopped); !errors.Is(err, runtime.ErrProjectStopNotSent) {
			t.Fatalf("the sealed STOP reached the writer: %v", err)
		}
		follow := make(chan error, 1)
		go func() {
			follow <- launchers.stopChecked(t.Context(), workerToken, "pod", shimwire.LauncherStop{ID: "next-stop", Generation: 1},
				func(context.Context) error { return nil })
		}()
		wire := readLauncherWrite(t, shimwire.NewReader(bufio.NewReader(peer)))
		if stop, ok := wire.(shimwire.LauncherStop); !ok || stop.ID != "next-stop" {
			t.Fatalf("the first frame on the wire was not the next STOP: %+v", wire)
		}
		if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherStopResult{ID: "next-stop", OK: true}); err != nil {
			t.Fatal(err)
		}
		if err := launcherStopAnswer(t, follow); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("after a partial frame the result remains uncertain", func(t *testing.T) {
		launchers, _, peer, _ := newLauncherWritePeer(t)
		frame := &runtime.ProjectStopFrame{}
		ctx, cancel := context.WithCancel(runtime.TrackProjectStopFrame(t.Context(), frame))
		defer cancel()
		stopped := make(chan error, 1)
		go func() {
			stopped <- launchers.stopChecked(ctx, workerToken, "pod", shimwire.LauncherStop{ID: "partial-stop", Generation: 1},
				func(context.Context) error { return nil })
		}()
		var firstByte [1]byte
		if n, err := peer.Read(firstByte[:]); n != 1 || err != nil {
			t.Fatalf("the launcher did not receive the partial STOP: read %d, %v", n, err)
		}
		if frame.Prevent() {
			t.Fatal("the partial frame was certified as unsent")
		}
		cancel()
		if err := launcherStopAnswer(t, stopped); !errors.Is(err, context.Canceled) || errors.Is(err, runtime.ErrProjectStopNotSent) {
			t.Fatalf("partial STOP returned %v, want uncertain cancellation", err)
		}
	})
}

func launcherStopAnswer(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(time.Second):
		t.Fatal("the launcher STOP did not return after the input was settled")
		return nil
	}
}

func readLauncherWrite(t *testing.T, reader *shimwire.Reader) shimwire.Frame {
	t.Helper()
	line, err := reader.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}
