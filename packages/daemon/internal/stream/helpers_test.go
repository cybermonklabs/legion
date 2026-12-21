package stream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// testClaim is the claim the default resolver hands out for testToken.
const (
	testClaim      claim.Token = "legion-acme-LEGION-1-tester"
	testToken                  = "boot-token-1"
	testGeneration uint64      = 3
	// wait bounds every test's wait for a connection to do something. Over a socket it is the
	// machine's 5 s; in a testing/synctest bubble (harnessOptions.pipe) it is the bubble's, which
	// pass only while nothing in the bubble can go on.
	wait = 5 * time.Second
)

// logRecorder is a slog handler that keeps every line the listener logs, message and
// attributes, so a test can assert the exact text an operator would read, and the level of each.
type logRecorder struct {
	mu      sync.Mutex
	lines   []string
	levels  []slog.Level
	records []slog.Record
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, record slog.Record) error {
	line := record.Message
	record.Attrs(func(attr slog.Attr) bool {
		line += " " + attr.String()
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	r.records = append(r.records, record.Clone())
	r.levels = append(r.levels, record.Level)
	return nil
}

// The listener logs through the logger it is given and never derives one; a handler that
// dropped attributes here would hide them from the assertions, so it refuses to be derived.
func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { panic("stream derived a logger") }
func (r *logRecorder) WithGroup(string) slog.Handler      { panic("stream derived a logger") }

func (r *logRecorder) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

// Levels is the level of each line Lines holds, in the same order.
func (r *logRecorder) Levels() []slog.Level {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.levels)
}

func (r *logRecorder) Records() []slog.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

// resolver counts its calls, so a test can assert a rejected hello resolved its token at most
// once and a malformed one never.
type resolver struct {
	calls atomic.Int32
	fn    HelloResolver
}

func (r *resolver) resolve(bootToken string) (claim.Token, uint64, bool, bool, error) {
	r.calls.Add(1)
	return r.fn(bootToken)
}

func defaultResolver() *resolver {
	return &resolver{fn: func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		if bootToken == testToken {
			return testClaim, testGeneration, false, true, nil
		}
		return "", 0, false, false, nil
	}}
}

// harness is one listener under test and the context that bounds it.
type harness struct {
	t        *testing.T
	listener *Listener
	logs     *logRecorder
	resolver *resolver
	cancel   context.CancelFunc
	drained  []Event
	done     bool
	// pipe is the in-memory listener the listener serves when harnessOptions.pipe asked for one,
	// and nil when it serves a socket.
	pipe *pipeListener
}

type harnessOptions struct {
	addr       string
	resolver   *resolver
	rpcTimeout time.Duration
	// launcherWait is Options.LauncherWait, for the tests that measure how long a launcher's
	// hello waits for an acceptor; zero leaves the listener's own default.
	launcherWait time.Duration
	listen       func(network, address string) (net.Listener, error)
	clock        Clock
	alerts       *fleetalert.Writer
	// pipe serves the listener over in-memory connections (pipeListener) in place of a socket,
	// for a test in a testing/synctest bubble: a goroutine blocked on a socket is not durably
	// blocked, so the bubble's clock would never move.
	pipe bool
}

func startListener(t *testing.T, options harnessOptions) *harness {
	t.Helper()
	if options.addr == "" {
		options.addr = "tcp://127.0.0.1:0"
	}
	if options.resolver == nil {
		options.resolver = defaultResolver()
	}
	if options.rpcTimeout == 0 {
		options.rpcTimeout = wait
	}
	logs := &logRecorder{}
	var pipe *pipeListener
	listen := options.listen
	if options.pipe {
		pipe = newPipeListener()
		listen = func(string, string) (net.Listener, error) { return pipe, nil }
	}
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := Listen(ctx, options.addr, options.resolver.resolve, Options{
		RPCTimeout:   options.rpcTimeout,
		LauncherWait: options.launcherWait,
		Listen:       listen,
		Log:          slog.New(logs),
		Clock:        options.clock,
		Alerts:       options.alerts,
	})
	if err != nil {
		cancel()
		t.Fatalf("Listen(%q): %v", options.addr, err)
	}
	h := &harness{t: t, listener: listener, logs: logs, resolver: options.resolver, cancel: cancel, pipe: pipe}
	t.Cleanup(func() { h.stop() })
	return h
}

// pipeListener is a net.Listener of in-memory connections: dial hands Accept one end of a new
// net.Pipe and returns the other. A pipe's reads and writes wait on its channels, which are made
// where the pipe is made, and on its deadlines' timers, each made where its deadline is set. In a
// testing/synctest bubble a goroutine of the bubble makes the pipe and sets every deadline, so a
// reader waiting for bytes, or a writer waiting for its reader, is durably blocked, and the
// bubble's clock moves only once neither end can go on. A second writer on one end waits on the
// pipe's mutex, which is not durable; each end here has one writer at a time (the daemon's
// Writer, and the test goroutine).
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	close  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.close.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

// dial is a new connection to the listener: the far end goes to Accept. A pipe holds no
// descriptor and runs no goroutine, so one a closed listener never took needs no close.
func (l *pipeListener) dial() (net.Conn, error) {
	listened, dialed := net.Pipe()
	select {
	case l.conns <- listened:
		return dialed, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// pipeAddr is a pipeListener's address, which names no socket.
type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

// next is the listener's next event, failing the test when none arrives.
func (h *harness) next() Event {
	h.t.Helper()
	select {
	case event, ok := <-h.listener.Events():
		if !ok {
			h.t.Fatal("Events() closed while an event was expected")
		}
		return event
	case <-time.After(wait):
		h.t.Fatal("no event within the wait")
		return nil
	}
}

// stop ends the listener and returns every event it had not yet handed to next, through the
// channel's close — which is the only way to prove an event was never emitted.
func (h *harness) stop() []Event {
	h.t.Helper()
	if h.done {
		return h.drained
	}
	h.done = true
	h.cancel()
	deadline := time.After(wait)
	for {
		select {
		case event, ok := <-h.listener.Events():
			if !ok {
				return h.drained
			}
			h.drained = append(h.drained, event)
		case <-deadline:
			h.t.Fatal("Events() did not close after the listener's context ended")
			return nil
		}
	}
}

// peer is a shim stand-in on the far side of one connection, a socket or an in-memory pipe: it
// writes raw lines and reads the daemon's frames back, keeping each line as it came off the wire
// (lines).
type peer struct {
	t      *testing.T
	conn   net.Conn
	frames chan shimwire.Frame
	closed chan struct{}
	writer *shimwire.Writer

	mu  sync.Mutex
	raw []string
}

// lines is every line the daemon has written so far, as it came off the wire.
func (p *peer) lines() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.raw)
}

func dial(t *testing.T, addr string) *peer {
	t.Helper()
	network, address, err := parseAddr(addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn, err := net.DialTimeout(network, address, wait)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	return newPeer(t, conn)
}

// newPeer is a peer on conn, reading the daemon's frames off it until it closes.
func newPeer(t *testing.T, conn net.Conn) *peer {
	t.Helper()
	p := &peer{
		t:      t,
		conn:   conn,
		frames: make(chan shimwire.Frame, 64),
		closed: make(chan struct{}),
		writer: shimwire.NewWriter(conn),
	}
	go func() {
		defer close(p.closed)
		reader := shimwire.NewReader(conn)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("the daemon wrote a line that is not a frame: %v", err)
				return
			}
			p.mu.Lock()
			p.raw = append(p.raw, string(line))
			p.mu.Unlock()
			p.frames <- frame
		}
	}()
	t.Cleanup(func() { conn.Close() })
	return p
}

func (p *peer) writeRaw(text string) {
	p.t.Helper()
	if _, err := io.WriteString(p.conn, text); err != nil {
		p.t.Fatalf("peer write: %v", err)
	}
}

func (p *peer) send(frame shimwire.Frame) {
	p.t.Helper()
	if err := p.writer.WriteFrame(frame); err != nil {
		p.t.Fatalf("peer write %s: %v", frame.FrameType(), err)
	}
}

func (p *peer) hello(bootToken string) {
	p.t.Helper()
	p.send(shimwire.Hello2{BootToken: bootToken})
}

// expect is the daemon's next frame, which must be of the given type.
func (p *peer) expect(frameType string) shimwire.Frame {
	p.t.Helper()
	var frame shimwire.Frame
	select {
	case frame = <-p.frames:
	case <-p.closed:
		select {
		case frame = <-p.frames:
		default:
			p.t.Fatalf("the daemon closed the connection while %s was expected", frameType)
		}
	case <-time.After(wait):
		p.t.Fatalf("the daemon sent no %s within the wait", frameType)
	}
	if frame.FrameType() != frameType {
		p.t.Fatalf("the daemon sent %s (%#v), want %s", frame.FrameType(), frame, frameType)
	}
	return frame
}

// awaitClosed is the daemon hanging up, with nothing sent first.
func (p *peer) awaitClosed() {
	p.t.Helper()
	select {
	case <-p.closed:
	case <-time.After(wait):
		p.t.Fatal("the daemon did not close the connection")
	}
	select {
	case frame := <-p.frames:
		p.t.Fatalf("the daemon sent %s before closing", frame.FrameType())
	default:
	}
}

func (p *peer) awaitHangUp() {
	p.t.Helper()
	select {
	case <-p.closed:
	case <-time.After(wait):
		p.t.Fatal("the daemon did not close the connection")
	}
}

// connect is a peer whose hello the listener accepted: hello sent, hello_ack read, and the
// Hello event consumed.
func (h *harness) connect(bootToken string) *peer {
	h.t.Helper()
	return h.connectWith(shimwire.Hello2{BootToken: bootToken})
}

// connectWith is connect with hello as the peer's hello.
func (h *harness) connectWith(hello shimwire.Hello2) *peer {
	h.t.Helper()
	p := h.dial()
	p.send(hello)
	p.expect(shimwire.TypeHelloAck)
	if event, ok := h.next().(Hello); !ok {
		h.t.Fatalf("first event = %#v, want Hello", event)
	}
	return p
}

// dial is a peer connected to h's listener: over a socket, or over an in-memory connection when
// h serves one (harnessOptions.pipe).
func (h *harness) dial() *peer {
	h.t.Helper()
	if h.pipe == nil {
		return dial(h.t, h.listener.Addr())
	}
	conn, err := h.pipe.dial()
	if err != nil {
		h.t.Fatalf("dial the in-memory listener: %v", err)
	}
	return newPeer(h.t, conn)
}

// negotiate answers the negotiation the connection sends ahead of its first agent request.
func (p *peer) negotiate() {
	p.t.Helper()
	request := p.expect(shimwire.TypeNegotiateProtocol).(shimwire.NegotiateProtocol)
	if request.ProtocolVersion != 2 {
		p.t.Fatalf("negotiate_protocol asked for version %d, want 2", request.ProtocolVersion)
	}
	p.send(shimwire.Response{ID: request.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
}

// conn is the listener's connection for testClaim as the concrete type, which is what carries
// Negotiate.
func (h *harness) conn() *Conn {
	h.t.Helper()
	found, ok := h.listener.Conn(testClaim)
	if !ok {
		h.t.Fatalf("no connection registered for %s", testClaim)
	}
	return found.(*Conn)
}

// async runs call on its own goroutine — every Conn request blocks until the peer answers,
// and the peer is driven from the test goroutine.
func async(call func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- call() }()
	return result
}

func awaitResult(t *testing.T, result <-chan error) error {
	t.Helper()
	return awaitReturn(t, result, "the call did not return within the wait")
}

// awaitReturn is what a call returned. The wait only ends a test that hangs, and failing says
// what did not happen.
func awaitReturn(t *testing.T, result <-chan error, failure string) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(wait):
		t.Fatal(failure)
		return nil
	}
}

// shortSocketPath is this package's socket path: a socket named worker-stream.sock in a
// directory of the test's own, placed by TMPDIR and falling back to /tmp for the socket path's
// length alone, so that the bind fits the limit testtmp.Socket holds a unix socket path to
// (docs/testing/unix-sockets-in-go-tests.md).
func shortSocketPath(t *testing.T) string {
	t.Helper()
	return testtmp.Socket(t, "worker-stream.sock")
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return encoded
}

func isClosed(err error) bool { return errors.Is(err, ErrClosed) }
