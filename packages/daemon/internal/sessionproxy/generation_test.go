package sessionproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// notThisProcess stands for the proxy's own process, so that this test's own connections are
// writer ones, which the generation bounds.
const notThisProcess = -1

// heldDialBound is how long a held writer dial waits for its context to be cancelled before it
// reports that nothing cancelled it.
const heldDialBound = 3 * time.Second

func TestGenerationWriterLifetime(t *testing.T) {
	t.Parallel()
	t.Run("independent-proof", func(t *testing.T) {
		up := newUpstream(t)
		gen := NewGeneration()
		proofGate := newGate(t, "Start's proof dial")
		defer proofGate.open()
		type proofSeen struct {
			remaining time.Duration
			bounded   bool
			err       error
		}
		seen := make(chan proofSeen, 1)
		dialer := &rowDialer{addr: up.listener.Addr().String(), proof: func(ctx context.Context) error {
			held := proofGate.hold(ctx)
			deadline, bounded := ctx.Deadline()
			seen <- proofSeen{remaining: time.Until(deadline), bounded: bounded, err: ctx.Err()}
			return held
		}}
		steps := newStepLog(t, StepAdmitted)
		defer steps.release()
		logged := &lockedLog{}
		socket := socketPath(t)
		type started struct {
			proxy *Proxy
			err   error
		}
		result := make(chan started, 1)
		go func() {
			proxy, err := Start(context.Background(), Config{
				Socket: socket, Instance: testInstance, ProofTimeout: testProofTimeout, NewDialer: dialer.build,
				Generation: gen, OnStep: steps.on, Log: logged, selfPID: notThisProcess,
			})
			result <- started{proxy: proxy, err: err}
		}()

		proofGate.waitReached(t)
		if n := gen.dialsInFlight(); n != 0 {
			t.Fatalf("the generation held %d writer dials during Start's proof dial, which takes none", n)
		}
		gen.End()
		proofGate.open()
		start := testwait.Receive(t, "Start to return after its proof dial", result)
		if start.err != nil {
			t.Fatalf("Start failed once the generation ended during its proof dial: %v; the proof dial does not depend on the generation", start.err)
		}
		t.Cleanup(func() { _ = start.proxy.Close() })
		_ = up.next(t).Close()
		proof := testwait.Receive(t, "the proof dial's context", seen)
		if proof.err != nil {
			t.Fatalf("the proof dial's context ended (%v) when the generation ended", proof.err)
		}
		if !proof.bounded || proof.remaining <= 0 || proof.remaining > testProofTimeout {
			t.Fatalf("the proof dial's context had %s left (bounded %t), want a bound within ProofTimeout %s", proof.remaining, proof.bounded, testProofTimeout)
		}

		client := dialProxy(t, socket)
		writeAll(t, client, "startup")
		// The connection waits at its admission until its write is in: the refusal that follows closes
		// it, and a close before the write would fail the write with a broken pipe.
		steps.gate.waitReached(t)
		steps.gate.open()
		got := steps.through(t)
		if n := dialer.writerDials(); n != 0 {
			t.Fatalf("%d writer dials started after the generation ended, want none", n)
		}
		if want := []Step{StepAdmitted, StepEndedBeforeDial}; !slices.Equal(got, want) {
			t.Fatalf("a writer connection after the generation ended went through %q, want %q", got, want)
		}
		expectClosed(t, client, "the writer client")
		logged.requireLine(t, fmt.Sprintf("sessionproxy: refused a connection to %s from pid %d: its generation ended before its dial", testInstance, steps.pid()))
	})

	t.Run("cancel-before-dial", func(t *testing.T) {
		up := newUpstream(t)
		gen := NewGeneration()
		steps := newStepLog(t, StepAdmitted)
		defer steps.release()
		dialer := &rowDialer{addr: up.listener.Addr().String()}
		logged := &lockedLog{}
		_, socket := startWriterProxy(t, up, Config{NewDialer: dialer.build, Generation: gen, OnStep: steps.on, Log: logged})

		client := dialProxy(t, socket)
		writeAll(t, client, "startup")
		steps.gate.waitReached(t)
		gen.End()
		steps.gate.open()

		got := steps.through(t)
		if n := dialer.writerDials(); n != 0 {
			t.Fatalf("%d writer dials started after the generation ended, want none", n)
		}
		if want := []Step{StepAdmitted, StepEndedBeforeDial}; !slices.Equal(got, want) {
			t.Fatalf("a connection admitted before the generation ended went through %q, want %q", got, want)
		}
		expectClosed(t, client, "the writer client")
		expectNoConnection(t, up)
		logged.requireLine(t, fmt.Sprintf("sessionproxy: refused a connection to %s from pid %d: its generation ended before its dial", testInstance, steps.pid()))
	})

	t.Run("cancel-in-dial", func(t *testing.T) {
		up := newUpstream(t)
		addr := up.listener.Addr().String()
		gen := NewGeneration()
		steps := newStepLog(t, "")
		registered := make(chan struct{})
		ended := make(chan error, 1)
		dialer := &rowDialer{addr: addr, writer: func(ctx context.Context) (net.Conn, error) {
			conn, err := dialTCP(ctx, addr)
			if err != nil {
				return nil, err
			}
			defer conn.Close()
			close(registered)
			select {
			case <-ctx.Done():
				ended <- ctx.Err()
				return nil, fmt.Errorf("dial the instance: %w", ctx.Err())
			case <-time.After(heldDialBound):
				ended <- nil
				return nil, errors.New("dial the instance: its context was never cancelled")
			}
		}}
		logged := &lockedLog{}
		_, socket := startWriterProxy(t, up, Config{NewDialer: dialer.build, Generation: gen, OnStep: steps.on, Log: logged})

		client := dialProxy(t, socket)
		writeAll(t, client, "startup")
		testwait.Receive(t, "the writer dial to start", registered)
		server := up.next(t)
		defer server.Close()
		if n := gen.dialsInFlight(); n != 1 {
			t.Fatalf("the generation held %d writer dials while one was in flight, want 1", n)
		}
		gen.End()

		err := testwait.ReceiveWithin(t, heldDialBound+2*time.Second, "the held writer dial's end", "the dial waits at most its own bound", ended)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the held writer dial ended with %v, want its context cancelled when the generation ended", err)
		}
		if got, want := steps.through(t), []Step{StepAdmitted, StepEndedInDial}; !slices.Equal(got, want) {
			t.Fatalf("a connection whose dial was in flight when the generation ended went through %q, want %q", got, want)
		}
		expectClosedEmpty(t, server, "the upstream the held dial reached")
		expectClosed(t, client, "the writer client")
		if n := dialer.writerDials(); n != 1 {
			t.Fatalf("%d writer dials started, want the one held", n)
		}
		logged.requireLine(t, fmt.Sprintf("sessionproxy: closed a connection to %s from pid %d: its generation ended during its dial, which returned: dial the instance: context canceled", testInstance, steps.pid()))

		// The production connector honors a context cancelled before its dial began: it returns
		// that context's error without asking the Cloud SQL dialer for a socket. Its dialer here is
		// nil, so any call into it panics.
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		var connectorErr error
		asked := func() (asked bool) {
			defer func() { asked = recover() != nil }()
			_, connectorErr = connectorDialer{}.Dial(cancelled, testInstance)
			return false
		}()
		if asked || !errors.Is(connectorErr, context.Canceled) {
			t.Fatalf("the connector, given a cancelled context, asked its dialer for a socket (%t) or returned %v; want context.Canceled before any dial", asked, connectorErr)
		}
	})

	t.Run("return-after-cancel", func(t *testing.T) {
		up := newUpstream(t)
		addr := up.listener.Addr().String()
		gen := NewGeneration()
		steps := newStepLog(t, "")
		registered := make(chan struct{})
		sawCancel := make(chan error, 1)
		handoff := newGate(t, "the connector's handoff")
		defer handoff.open()
		dialer := &rowDialer{addr: addr, writer: func(ctx context.Context) (net.Conn, error) {
			conn, err := dialTCP(ctx, addr)
			if err != nil {
				return nil, err
			}
			close(registered)
			select {
			case <-ctx.Done():
				sawCancel <- ctx.Err()
			case <-time.After(heldDialBound):
				sawCancel <- nil
			}
			_ = handoff.hold(context.Background())
			return conn, nil
		}}
		logged := &lockedLog{}
		_, socket := startWriterProxy(t, up, Config{NewDialer: dialer.build, Generation: gen, OnStep: steps.on, Log: logged})

		client := dialProxy(t, socket)
		writeAll(t, client, "startup")
		testwait.Receive(t, "the writer dial to start", registered)
		server := up.next(t)
		defer server.Close()
		gen.End()

		err := testwait.ReceiveWithin(t, heldDialBound+2*time.Second, "the held writer dial's cancellation", "the dial waits at most its own bound", sawCancel)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the held writer dial saw %v, want its context cancelled when the generation ended", err)
		}
		expectClosed(t, client, "the writer client, while the connector still held its dial")
		handoff.open()
		if got, want := steps.through(t), []Step{StepAdmitted, StepEndedInDial}; !slices.Equal(got, want) {
			t.Fatalf("a connection whose cancelled dial still returned went through %q, want %q", got, want)
		}
		expectClosedEmpty(t, server, "the upstream connection the cancelled dial returned")
		logged.requireLine(t, fmt.Sprintf("sessionproxy: closed a connection to %s from pid %d and the connection its dial returned: its generation ended during that dial", testInstance, steps.pid()))
	})

	t.Run("cancel-before-forward", func(t *testing.T) {
		up := newUpstream(t)
		gen := NewGeneration()
		steps := newStepLog(t, StepDialed)
		defer steps.release()
		dialer := &rowDialer{addr: up.listener.Addr().String()}
		logged := &lockedLog{}
		_, socket := startWriterProxy(t, up, Config{NewDialer: dialer.build, Generation: gen, OnStep: steps.on, Log: logged})

		client := dialProxy(t, socket)
		writeAll(t, client, "startup")
		steps.gate.waitReached(t)
		server := up.next(t)
		defer server.Close()
		gen.End()
		steps.gate.open()

		expectClosedEmpty(t, server, "the upstream the successful dial reached")
		if got, want := steps.through(t), []Step{StepAdmitted, StepDialed, StepEndedBeforeForward}; !slices.Equal(got, want) {
			t.Fatalf("a connection dialed before the generation ended went through %q, want %q", got, want)
		}
		expectClosed(t, client, "the writer client")
		if n := dialer.writerDials(); n != 1 {
			t.Fatalf("%d writer dials started, want the one that succeeded", n)
		}
		logged.requireLine(t, fmt.Sprintf("sessionproxy: closed a connection to %s from pid %d and its dialed connection: its generation ended before forwarding began", testInstance, steps.pid()))
	})

	t.Run("committed-drain", func(t *testing.T) {
		const drain = 300 * time.Millisecond
		up := newUpstream(t)
		gen := NewGeneration()
		steps := newStepLog(t, "")
		dialer := &rowDialer{addr: up.listener.Addr().String()}
		proxy, socket := startWriterProxy(t, up, Config{NewDialer: dialer.build, Generation: gen, OnStep: steps.on, Drain: drain})

		client := dialProxy(t, socket)
		if got, want := steps.through(t), []Step{StepAdmitted, StepDialed, StepForwarding}; !slices.Equal(got, want) {
			t.Fatalf("a writer connection went through %q, want %q", got, want)
		}
		server := up.next(t)
		defer server.Close()
		roundTrip(t, client, server, "before the end")
		gen.End()
		roundTrip(t, client, server, "after the end")

		closed := make(chan error, 1)
		began := time.Now()
		go func() { closed <- proxy.Close() }()
		select {
		case err := <-closed:
			if err != nil {
				t.Fatalf("Close: %v", err)
			}
		case <-time.After(drain + 2*time.Second):
			_ = client.Close()
			_ = server.Close()
			t.Fatalf("Close did not return within %s of its %s drain: the committed connection is not in the set Close drains", 2*time.Second, drain)
		}
		if waited := time.Since(began); waited < drain {
			t.Fatalf("Close returned after %s, before the committed connection's %s drain", waited, drain)
		}
		expectClosed(t, client, "the writer client, at the drain's end")
		expectClosedEmpty(t, server, "the upstream, at the drain's end")
	})
}

// TestTheLaunchersOwnConnectionsOutliveItsGeneration checks that a connection from the proxy's own
// process, the launcher, is no writer one: it lives until Close, after the generation ended.
func TestTheLaunchersOwnConnectionsOutliveItsGeneration(t *testing.T) {
	t.Parallel()
	requirePeerReads(t)
	up := newUpstream(t)
	gen := NewGeneration()
	gen.End()
	steps := newStepLog(t, "")
	dialer := &rowDialer{addr: up.listener.Addr().String()}
	socket := socketPath(t)
	proxy := startConfigured(context.Background(), t, up, Config{Socket: socket, NewDialer: dialer.build, Generation: gen, OnStep: steps.on})
	t.Cleanup(func() { _ = proxy.Close() })

	client := dialProxy(t, socket)
	if got, want := steps.through(t), []Step{StepAdmitted, StepDialed, StepForwarding}; !slices.Equal(got, want) {
		t.Fatalf("the launcher's own connection after its generation ended went through %q, want %q", got, want)
	}
	server := up.next(t)
	defer server.Close()
	roundTrip(t, client, server, "the launcher's own lookup")
}

func (g *Generation) dialsInFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.dialing)
}

// gate holds a goroutine at one boundary until the test opens it.
type gate struct {
	what      string
	reached   chan struct{}
	release   chan struct{}
	reachOnce sync.Once
	openOnce  sync.Once
}

func newGate(t *testing.T, what string) *gate {
	g := &gate{what: what, reached: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

// gateBound is the longest a gate holds, so that a row whose check is broken fails instead of
// holding a connection that Close then waits for.
const gateBound = 10 * time.Second

// hold reports the gate reached, then waits until it opens, ctx ends or gateBound passes, and
// returns why it stopped holding where the gate did not open.
func (g *gate) hold(ctx context.Context) error {
	g.reachOnce.Do(func() { close(g.reached) })
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(gateBound):
		return fmt.Errorf("%s was not opened within %s", g.what, gateBound)
	}
}

func (g *gate) open() { g.openOnce.Do(func() { close(g.release) }) }

func (g *gate) waitReached(t *testing.T) {
	t.Helper()
	testwait.Receive(t, g.what+" to be held", g.reached)
}

// stepLog records each Step the proxy reports and, where holdAt is set, holds the connection there.
type stepLog struct {
	holdAt Step
	gate   *gate
	seen   chan Step

	mu    sync.Mutex
	steps []Step
	peer  Peer
}

func newStepLog(t *testing.T, holdAt Step) *stepLog {
	s := &stepLog{holdAt: holdAt, seen: make(chan Step, 16)}
	if holdAt != "" {
		s.gate = newGate(t, "the connection at its "+string(holdAt)+" step")
	}
	return s
}

// release opens the step gate, where there is one. A row defers it, so that it runs before the
// proxy's Close cleanup.
func (s *stepLog) release() {
	if s.gate != nil {
		s.gate.open()
	}
}

func (s *stepLog) on(step Step, peer Peer) {
	s.mu.Lock()
	s.steps = append(s.steps, step)
	s.peer = peer
	s.mu.Unlock()
	s.seen <- step
	if step == s.holdAt {
		_ = s.gate.hold(context.Background())
	}
}

// through waits for the connection's last step, the forwarding commit or a generation's refusal,
// and returns every step it took.
func (s *stepLog) through(t *testing.T) []Step {
	t.Helper()
	for {
		step := testwait.ReceiveWithin(t, 10*time.Second, "the connection's next step", "each step follows the one before at once", s.seen)
		if slices.Contains([]Step{StepForwarding, StepEndedBeforeDial, StepEndedInDial, StepEndedBeforeForward}, step) {
			s.mu.Lock()
			defer s.mu.Unlock()
			return slices.Clone(s.steps)
		}
	}
}

func (s *stepLog) pid() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peer.PID
}

// rowDialer dials the test upstream. Its first dial is Start's proof, which proof, where set, runs
// before; each later one is a writer connection's, which writer, where set, makes.
type rowDialer struct {
	addr   string
	proof  func(ctx context.Context) error
	writer func(ctx context.Context) (net.Conn, error)

	mu    sync.Mutex
	dials int
}

func (d *rowDialer) Dial(ctx context.Context, _ string) (net.Conn, error) {
	d.mu.Lock()
	d.dials++
	first := d.dials == 1
	d.mu.Unlock()
	switch {
	case first && d.proof != nil:
		if err := d.proof(ctx); err != nil {
			return nil, err
		}
	case !first && d.writer != nil:
		return d.writer(ctx)
	}
	return dialTCP(ctx, d.addr)
}

func (d *rowDialer) Close() error { return nil }

func (d *rowDialer) build(context.Context, Signer) (Dialer, error) { return d, nil }

func (d *rowDialer) writerDials() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return max(d.dials-1, 0)
}

func dialTCP(ctx context.Context, addr string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", addr)
}

func startWriterProxy(t *testing.T, up *upstream, cfg Config) (*Proxy, string) {
	t.Helper()
	cfg.Socket, cfg.selfPID = socketPath(t), notThisProcess
	proxy := startConfigured(context.Background(), t, up, cfg)
	t.Cleanup(func() { _ = proxy.Close() })
	return proxy, cfg.Socket
}

func dialProxy(t *testing.T, socket string) net.Conn {
	t.Helper()
	client, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func roundTrip(t *testing.T, client, server net.Conn, payload string) {
	t.Helper()
	writeAll(t, client, payload)
	if got := readString(t, server, len(payload)); got != payload {
		t.Fatalf("the upstream read %q, want %q", got, payload)
	}
	writeAll(t, server, payload)
	if got := readString(t, client, len(payload)); got != payload {
		t.Fatalf("the client read %q, want %q", got, payload)
	}
}

// expectClosedEmpty reads conn to its end and requires that no byte came through the proxy and that
// the proxy closed it.
func expectClosedEmpty(t *testing.T, conn net.Conn, who string) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set a read deadline: %v", err)
	}
	got, err := io.ReadAll(conn)
	if len(got) != 0 {
		t.Fatalf("%s received %q through the proxy, want no byte", who, got)
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("%s is still open: %v", who, err)
	}
}

func expectNoConnection(t *testing.T, up *upstream) {
	t.Helper()
	select {
	case conn := <-up.accepted:
		_ = conn.Close()
		t.Fatal("the upstream accepted a writer connection, want none")
	case <-time.After(200 * time.Millisecond):
	}
}

type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) requireLine(t *testing.T, want string) {
	t.Helper()
	l.mu.Lock()
	text := l.b.String()
	l.mu.Unlock()
	if !slices.Contains(strings.Split(text, "\n"), want) {
		t.Fatalf("the proxy's log has no line %q; it is %q", want, text)
	}
}
