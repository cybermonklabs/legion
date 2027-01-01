package bus

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

type exitCloseSocket struct {
	net.Conn
	closes  atomic.Int64
	lingers atomic.Int64
	writes  atomic.Int64
}

func (c *exitCloseSocket) Write(p []byte) (int, error) {
	c.writes.Add(1)
	return c.Conn.Write(p)
}

func (c *exitCloseSocket) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

func (c *exitCloseSocket) SetLinger(seconds int) error {
	c.lingers.Add(1)
	if socket, ok := c.Conn.(interface{ SetLinger(int) error }); ok {
		return socket.SetLinger(seconds)
	}
	return nil
}

func recordExitCloseSocket(t *testing.T, conn *nats.Conn) *exitCloseSocket {
	t.Helper()
	return recordDialerSocket(t, conn.Opts.CustomDialer.(*severableDialer))
}

func recordDialerSocket(t *testing.T, dialer *severableDialer) *exitCloseSocket {
	t.Helper()
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	var recorded *exitCloseSocket
	for _, ref := range dialer.open {
		if kept := ref.Value(); kept != nil {
			if recorded != nil {
				t.Fatal("control: more than one transport is live before capture")
			}
			recorded = &exitCloseSocket{Conn: kept.socket}
			kept.socket = recorded
		}
	}
	if recorded == nil {
		t.Fatal("control: the connection has no live raw transport")
	}
	return recorded
}

func exitCloseClient(t *testing.T, uri string) *Client {
	t.Helper()
	conn, err := Dial(t.Name(), []string{uri}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("dial the original connection: %v", err)
	}
	client := &Client{name: t.Name(), urls: []string{uri}, stopCh: make(chan struct{})}
	if err := client.install(conn, false, true); err != nil {
		conn.Close()
		t.Fatalf("install the original connection: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func callExitClose(t *testing.T, call func()) (uint64, <-chan struct{}) {
	t.Helper()
	started := make(chan uint64, 1)
	returned := make(chan struct{})
	go func() {
		started <- goroutinetest.ID()
		call()
		close(returned)
	}()
	return testwait.Receive(t, "the retained operation's goroutine to start", started), returned
}

func awaitExitCloseFrame(t *testing.T, id uint64, frame string, returned <-chan struct{}) {
	t.Helper()
	testwait.Until(t, "the retained operation to wait in "+frame, func() (string, bool) {
		select {
		case <-returned:
			t.Fatalf("the retained operation returned before waiting in %s", frame)
		default:
		}
		trace, live := goroutinetest.Trace(id)
		header, _, _ := strings.Cut(trace, "\n")
		waiting := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, live && waiting && strings.Contains(trace, frame)
	})
}

func TestCapturedCloseFlushesAHealthyConnection(t *testing.T) {
	t.Parallel()
	const subject = "testbus.exit-close.healthy"
	_, received := markerSubscriber(t, subject)
	client, _ := heldHandshakeClient(t)
	conn := client.Connection()
	socket := recordExitCloseSocket(t, conn)
	closeIt, release, _ := client.CaptureClose()
	if err := conn.Publish(subject, []byte("healthy")); err != nil {
		t.Fatalf("publish on the captured connection before Close: %v", err)
	}
	testwait.Returns(t, "the captured graceful Close and keeper to return", closeIt)
	if message := testwait.Receive(t, "the healthy marker flushed before Close returned", received); string(message.Data) != "healthy" {
		t.Fatalf("received %q, want healthy", message.Data)
	}
	if !conn.IsClosed() {
		t.Fatalf("the captured Close returned with connection status %v", conn.Status())
	}
	if client.keeperDone == nil {
		t.Fatal("control: the owning client started no keeper")
	}
	select {
	case <-client.keeperDone:
	default:
		t.Fatal("the captured Close returned before its keeper")
	}
	release()
	release()
	if got := socket.closes.Load(); got != 1 {
		t.Fatalf("repeated terminal release closed the captured raw socket %d times, want once", got)
	}
	if got := socket.lingers.Load(); got != 0 {
		t.Fatalf("captured Close or release changed socket linger %d times", got)
	}
}

func TestCapturedCloseWaitsForTheActualKeeperReturn(t *testing.T) {
	t.Parallel()
	start := time.Now()
	keeps := clocktest.New(start)
	entered := make(chan struct{})
	resume := make(chan struct{})
	open := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(open)
	var armed atomic.Bool
	read := func(ctx context.Context, conn *nats.Conn) (string, error) {
		if armed.CompareAndSwap(true, false) {
			close(entered)
			<-resume
		}
		return natsversion.ConnectedVersion(ctx, conn)
	}
	client, _ := heldHandshakeClient(t, WithKeepClock(keeps), WithKeepInterval(time.Minute), WithConnectedVersion(read))
	keeps.AwaitArmedAt(t, "the keeper's first pass", start.Add(time.Minute))
	armed.Store(true)
	keeps.Advance(time.Minute)
	testwait.Receive(t, "the actual keeper to enter its held version read", entered)
	closeIt, release, _ := client.CaptureClose()
	defer release()
	id, returned := callExitClose(t, closeIt)
	awaitExitCloseFrame(t, id, ".(*Client).awaitKeeper(", returned)
	release()
	awaitExitCloseFrame(t, id, ".(*Client).awaitKeeper(", returned)
	open()
	testwait.Receive(t, "Close to return after its keeper's actual return", returned)
	select {
	case <-client.keeperDone:
	default:
		t.Fatal("Close returned with the keeper still running")
	}
}

//nolint:paralleltest // HoldStalledWrite inspects all goroutine stacks to find the stalled transport write.
func TestCapturedCloseReleasesAStalledRawWriteWithoutReset(t *testing.T) {
	testnats.RequireSocketQueues(t)
	for _, withClientReader := range []bool{false, true} {
		name := "only the NATS lock is held"
		if withClientReader {
			name = "a reader also holds the Client lock"
		}
		t.Run(name, func(t *testing.T) {
			client, hold := heldHandshakeClient(t)
			conn := client.Connection()
			socket := recordExitCloseSocket(t, conn)
			thaw := hold.HoldStalledWrite(t, conn)
			defer thaw()
			if t.Failed() {
				return
			}
			var readerReturned <-chan struct{}
			if withClientReader {
				id, returned := callExitClose(t, func() { _ = client.ResendRefusedCore() })
				readerReturned = returned
				awaitExitCloseFrame(t, id, ".(*Conn).Status(", returned)
			}
			var closeIt, release func()
			testwait.Returns(t, "capture to return without the held Client or NATS lock", func() {
				closeIt, release, _ = client.CaptureClose()
			})
			if got := socket.closes.Load(); got != 0 {
				t.Fatalf("capture closed its live transport %d times before terminal release", got)
			}
			id, returned := callExitClose(t, closeIt)
			testwait.Eventually(t, "the actual captured Close to stop its client", client.stopped)
			awaitExitCloseFrame(t, id, ".(*Client).closeOn(", returned)
			testnats.RequireLockHeld(t, conn)
			testwait.Returns(t, "terminal release to return while the proxy remains frozen", release)
			testwait.Receive(t, "the actual Close to return without thawing the stalled transport", returned)
			if readerReturned != nil {
				testwait.Receive(t, "the actual Client-lock reader to return after raw release", readerReturned)
			}
			release()
			if got := socket.closes.Load(); got != 1 {
				t.Fatalf("terminal release closed the captured raw socket %d times, want once", got)
			}
			if got := socket.lingers.Load(); got != 0 {
				t.Fatalf("the captured stalled transport changed linger %d times", got)
			}
			if !conn.IsClosed() {
				t.Fatalf("Close returned with connection status %v", conn.Status())
			}
		})
	}
}

func TestCapturedCloseRejectsLaterDialsAndInstallsWithoutClosingAnotherConnection(t *testing.T) {
	t.Parallel()
	const subject = "testbus.exit-close.other"
	_, received := markerSubscriber(t, subject)
	client, _ := heldHandshakeClient(t)
	captured := client.Connection()
	address := captured.ConnectedAddr()
	other, err := Dial(t.Name(), []string{testnats.URL(t)}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("dial the independent connection: %v", err)
	}
	t.Cleanup(other.Close)
	closeIt, release, _ := client.CaptureClose()
	for _, dialedUp := range []bool{false, true} {
		if err := client.install(other, false, dialedUp); !errors.Is(err, errStopped) {
			t.Fatalf("install after capture (dialedUp=%t) = %v, want errStopped", dialedUp, err)
		}
	}
	if conn, err := captured.Opts.CustomDialer.Dial("tcp", address); !errors.Is(err, errStopped) {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("redial after capture = %v, want errStopped", err)
	}
	release()
	closeIt()
	if client.Connection() != captured {
		t.Fatal("the captured Client installed a different connection")
	}
	if err := other.Publish(subject, []byte("independent")); err != nil {
		t.Fatalf("publish on the independent connection after captured release: %v", err)
	}
	if err := other.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the independent connection: %v", err)
	}
	if message := testwait.Receive(t, "the independently owned connection's marker", received); string(message.Data) != "independent" {
		t.Fatalf("received %q, want independent", message.Data)
	}
}

func TestAFlushOrAPublishThatTheCaptureRefusedIsNoSuccess(t *testing.T) {
	t.Parallel()
	client, _ := heldHandshakeClient(t)
	conn := client.Connection()
	closeIt, release, joinTransport := client.CaptureClose()
	t.Cleanup(func() {
		release()
		closeIt()
		joinTransport()
	})
	for _, call := range []struct {
		name string
		make func() error
	}{
		{"flush", func() error { return flushUnder(t.Context(), conn) }},
		{"publish", func() error {
			return publishUnder(t.Context(), conn, &nats.Msg{Subject: "testbus.exit-close.refused"})
		}},
	} {
		if err := call.make(); !errors.Is(err, nats.ErrConnectionClosed) {
			t.Errorf("a %s that the capture refused answered %v while its context was live, want %v", call.name, err, nats.ErrConnectionClosed)
		}
	}
	if err := awaitConnected(t.Context(), conn); !errors.Is(err, ErrReconnecting) || strings.Contains(err.Error(), "%!") {
		t.Errorf("a wait for the connection that the capture refused answered %v, want %v with no missing cause in its text", err, ErrReconnecting)
	}
}

func TestCapturedCloseKeepsItsIdentityIfTheClientFieldChanges(t *testing.T) {
	t.Parallel()
	const subject = "testbus.exit-close.identity"
	_, received := markerSubscriber(t, subject)
	client := exitCloseClient(t, testnats.URL(t))
	captured := client.Connection()
	other := testnats.Connect(t, testnats.URL(t))
	closeIt, release, _ := client.CaptureClose()
	client.mu.Lock()
	client.Conn = other
	client.mu.Unlock()
	t.Cleanup(func() {
		client.mu.Lock()
		client.Conn = captured
		client.mu.Unlock()
	})
	repeatedClose, repeatedRelease, _ := client.CaptureClose()
	release()
	repeatedRelease()
	testwait.Returns(t, "the original captured Close", closeIt)
	testwait.Returns(t, "the repeated capture's Close", repeatedClose)
	if !captured.IsClosed() {
		t.Fatalf("the captured connection is %v after its Close returned", captured.Status())
	}
	if err := other.Publish(subject, []byte("not-captured")); err != nil {
		t.Fatalf("the captured Close closed the changed Client field: %v", err)
	}
	if err := other.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the connection that was not captured: %v", err)
	}
	if message := testwait.Receive(t, "the connection outside the capture to remain usable", received); string(message.Data) != "not-captured" {
		t.Fatalf("received %q, want not-captured", message.Data)
	}
}

func TestCapturedCloseLingerRecorderDetectsASeverReset(t *testing.T) {
	t.Parallel()
	conn, err := Dial(t.Name(), []string{testnats.URL(t)}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("dial the reset control: %v", err)
	}
	t.Cleanup(conn.Close)
	socket := recordExitCloseSocket(t, conn)
	Sever(conn)
	if got := socket.lingers.Load(); got == 0 {
		t.Fatal("control: the recorder did not detect Sever's SetLinger call")
	}
}

func TestCapturedCloseRejectsAnInstallAlreadyWaitingOnItsCandidate(t *testing.T) {
	t.Parallel()
	client, _ := heldHandshakeClient(t)
	captured := client.Connection()
	candidateHold := testnats.StartHandshakeHold(t, testnats.URL(t))
	candidate, err := Dial(t.Name(), []string{candidateHold.URL()}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("dial the install candidate: %v", err)
	}
	t.Cleanup(candidate.Close)
	client.mu.Lock()
	client.installing = candidate
	client.mu.Unlock()
	unlock := candidateHold.HoldWriteLockUnfrozen(t, candidate)
	installed := make(chan error, 1)
	id, returned := callExitClose(t, func() { installed <- client.install(candidate, false, true) })
	awaitExitCloseFrame(t, id, ".(*Conn).MaxPayload(", returned)
	closeIt, release, _ := client.CaptureClose()
	unlock()
	if err := testwait.Receive(t, "the already-running install to reject its candidate", installed); !errors.Is(err, errStopped) {
		t.Fatalf("the concurrent install returned %v, want errStopped", err)
	}
	testwait.Receive(t, "the concurrent install's actual return", returned)
	release()
	closeIt()
	if client.Connection() != captured {
		t.Fatal("an install that began before capture replaced the captured connection")
	}
	client.mu.Lock()
	installing := client.installing
	client.mu.Unlock()
	if installing != nil {
		t.Fatal("the client still counts the rejected candidate as the connection it installs")
	}
	if err := candidate.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("capture or release closed the never-adopted install candidate: %v", err)
	}
}

type exitCloseDialAttempt struct {
	ctx    context.Context
	socket *exitCloseSocket
}

type exitCloseHeldDial struct {
	started chan exitCloseDialAttempt
	resume  chan struct{}
}

func (d *exitCloseHeldDial) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	socket := &exitCloseSocket{Conn: conn}
	if slot, ok := ctx.Value(socketSlot{}).(*net.Conn); ok {
		*slot = socket
	}
	d.started <- exitCloseDialAttempt{ctx: ctx, socket: socket}
	<-d.resume
	return socket, nil
}

func TestCapturedCloseFencesAnInFlightReplacementDial(t *testing.T) {
	t.Parallel()
	for _, capture := range []bool{false, true} {
		name := "without capture the replacement installs"
		if capture {
			name = "capture rejects the same in-flight raw dial"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := exitCloseClient(t, testnats.URL(t))
			old := client.Connection()
			held := &exitCloseHeldDial{started: make(chan exitCloseDialAttempt, 1), resume: make(chan struct{})}
			open := sync.OnceFunc(func() { close(held.resume) })
			t.Cleanup(open)
			client.dialer = &socks5Dialer{proxy: held, timeout: time.Minute, lastErr: new(atomic.Pointer[error])}
			old.Close()
			replaced := make(chan error, 1)
			go func() { replaced <- client.ensureConnWithContext(testwait.Context(t)) }()
			attempt := testwait.Receive(t, "the replacement's actual raw dial before it hands over its socket", held.started)
			t.Cleanup(func() { _ = attempt.socket.Close() })
			var closeIt, release func()
			if capture {
				closeIt, release, _ = client.CaptureClose()
				select {
				case <-attempt.ctx.Done():
				default:
					t.Fatal("capture did not reach the in-flight replacement's raw dial context")
				}
				if got := attempt.socket.closes.Load(); got != 0 {
					t.Fatalf("capture closed the unreturned replacement socket %d times", got)
				}
			}
			open()
			err := testwait.Receive(t, "the replacement call's actual return", replaced)
			if capture {
				if !errors.Is(err, errStopped) {
					t.Fatalf("the fenced replacement returned %v, want errStopped", err)
				}
				if client.Connection() != old {
					t.Fatal("the fenced raw dial installed a replacement")
				}
				if got := attempt.socket.closes.Load(); got != 1 {
					t.Fatalf("the rejected raw dial closed its own socket %d times, want once", got)
				}
				if got := attempt.socket.writes.Load(); got != 0 {
					t.Fatalf("the rejected raw dial was handed to NATS and wrote %d times, want 0", got)
				}
				if err := client.ensureConnWithContext(testwait.Context(t)); !errors.Is(err, errStopped) {
					t.Fatalf("a later replacement after capture returned %v, want errStopped", err)
				}
				select {
				case <-held.started:
					t.Fatal("capture admitted another raw replacement dial")
				default:
				}
				release()
				closeIt()
			} else {
				if err != nil {
					t.Fatalf("control: replacement without capture returned %v", err)
				}
				if client.Connection() == old {
					t.Fatal("control: the raw dial did not install a replacement without capture")
				}
				if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("control: the replacement is not usable: %v", err)
				}
			}
			if got := attempt.socket.lingers.Load(); got != 0 {
				t.Fatalf("the replacement dial's cleanup changed linger %d times", got)
			}
		})
	}
}

func TestCapturedCloseDoesNotReleaseANeverInstalledHandshake(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client := exitCloseClient(t, hold.URL())
	old := client.Connection()
	old.Close()
	reached := hold.Hold()
	t.Cleanup(hold.Release)
	held := &exitCloseHeldDial{started: make(chan exitCloseDialAttempt, 1), resume: make(chan struct{})}
	close(held.resume)
	client.dialer = &socks5Dialer{proxy: held, timeout: time.Minute, lastErr: new(atomic.Pointer[error])}
	replaced := make(chan error, 1)
	go func() { replaced <- client.ensureConnWithContext(testwait.Context(t)) }()
	attempt := testwait.Receive(t, "the replacement's raw dial", held.started)
	testwait.Receive(t, "the replacement to reach the held NATS handshake", reached)
	closeIt, release, _ := client.CaptureClose()
	release()
	if got := attempt.socket.closes.Load(); got != 0 {
		t.Fatalf("the captured release closed a never-installed candidate's raw socket %d times", got)
	}
	select {
	case err := <-replaced:
		t.Fatalf("the never-installed handshake returned %v before its protocol hold was released", err)
	default:
	}
	hold.Release()
	if err := testwait.Receive(t, "the rejected replacement's actual return and cleanup", replaced); !errors.Is(err, errStopped) {
		t.Fatalf("the replacement returned %v, want errStopped", err)
	}
	if client.Connection() != old {
		t.Fatal("the completed handshake replaced the captured connection")
	}
	if got := attempt.socket.lingers.Load(); got != 0 {
		t.Fatalf("cleanup of the never-installed handshake changed linger %d times", got)
	}
	testwait.Receive(t, "the rejected handshake's transport to end after its own Close", hold.Ended())
	testwait.Returns(t, "the captured old connection's Close", closeIt)
}
