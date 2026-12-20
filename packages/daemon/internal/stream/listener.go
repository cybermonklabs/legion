// Package stream is the daemon's end of the worker stream: the one listener every
// `legion worker-shim` dials — over a unix socket under tmux, over TCP from a pod — the hello that
// authenticates a shim by its pane's boot token, and the connection that carries the daemon's
// requests to Oh My Pi and its turn facts back.
//
// It is a peer of the runtime, not a part of it. The runtime reports process facts; this package
// reports agent facts (Events), and hands out connections by claim (Conn, Await) — which is how
// the runtime reaches an agent for a graceful stop without importing this package: the Listener
// is the runtime.Conns it is constructed with.
//
// Behaviour was ported from a TypeScript listener and RPC client that this repository's history
// holds; a `worker-stream-listener.ts:N` or `worker-rpc.ts:N` citation at a rule names that source
// there. The structure is Go's.
package stream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.Conns = (*Listener)(nil)

// ErrListenerClosed is Await on a listener whose context has ended.
var ErrListenerClosed = errors.New("worker stream listener closed")

// HelloResolver maps a hello's boot token to the claim it was minted for, from the persisted
// hash — the shim re-sends its hello on every reconnect, a daemon restart included, so a token
// resolves for the claim's whole life. ok is false for a token nothing minted; stale is true for
// one minted for a generation the claim has since left. err is the daemon failing to resolve the
// token at all — its store did not answer — which says nothing about the token: the hello is
// neither accepted nor refused, and its connection closes unacked, which the shim redials as it
// does any hello it gets no ack for, resolving the token again.
type HelloResolver func(bootToken string) (c claim.Token, generation uint64, stale bool, ok bool, err error)

// LauncherResolver accepts a role launcher's independent hello. It is separate from HelloResolver:
// a launcher never binds a claim's child shim connection or emits an agent Event. An accepted
// launcher's acknowledgement is the resolver's whole answer, which the listener writes as it is
// given: every member the daemon hands a launcher on that line (the memory guard's settings,
// shimwire.LauncherHelloAck.MemoryGuard, and the cache trimmer's, LauncherHelloAck.VolumeTrim,
// among them) is decided where the launcher is accepted, so a change that adds a member edits the
// one constructor that builds the ack and never this listener. A refusal returns the zero ack,
// which nothing writes.
type LauncherResolver func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string)

// LauncherHandler owns one authenticated launcher connection after the listener has written its
// acknowledgement. It reads launcher state/results and writes start/stop commands; returning ends
// only this launcher connection.
type LauncherHandler interface {
	ServeLauncher(net.Conn, *bufio.Reader, *shimwire.Writer)
}

// defaultLauncherWait is how long a launcher's hello waits for an acceptor when Options names no
// bound of its own. Thirty seconds is over the boot it was measured on, where the pod runtime
// installs its acceptor once it is built and its informer caches have synced, and well under the
// hello's own read deadline, worker_rpc_timeout_seconds, 200 seconds in that deployment: a wait
// bounded only by that deadline would hold a launcher silent for over three minutes on a boot
// that never installs one, while a refusal costs the launcher one reconnect and keeps it dialling.
const defaultLauncherWait = 30 * time.Second

// Options are the listener's settings.
type Options struct {
	// RPCTimeout is worker_rpc_timeout_seconds: how long a connection has to complete its hello,
	// and the bound on every request's answer (worker-stream-listener.ts:19-21).
	RPCTimeout time.Duration
	// LauncherWait is how long a launcher's hello waits for the acceptor before it is refused by
	// name; zero is defaultLauncherWait. The wait never outlives the hello's own read deadline,
	// whatever this says, so a parked hello cannot outlast the connection carrying it.
	LauncherWait time.Duration
	// Log receives the listener's lines; nil is slog.Default().
	Log *slog.Logger
	// Listen takes the listener for the address Listen was given, as net.Listen takes network and
	// address; nil binds it (listen). It is nil in production: the daemon passes its
	// overrides.streamListen, which Run never sets. A test that must keep a fixed port across two
	// listeners hands over one of a socket it holds for its whole run, so no other program can take
	// the port between them (the daemon test's controllerSandboxRig).
	Listen func(network, address string) (net.Listener, error)
	// A nil Clock uses wall time; only the lock-out's report and silence window use it.
	Clock Clock
	// A nil Alerts writes no fleet alert; Listen closes lock-out lines from the previous daemon.
	Alerts *fleetalert.Writer
	// Modes is what a deployment whose panes run as a Unix user of their own gives the unix
	// socket right after the bind: that user's group and 0660, so its shims connect
	// (paneuser.Modes.Socket). The zero Modes is a deployment that names no pane user, and the
	// socket then keeps the mode the kernel made it under the daemon's own umask, as it always
	// has. A TCP listener has no socket file and ignores this.
	Modes paneuser.Modes
}

// Listener accepts shim connections and keeps the live one for each claim. Its life is the
// context Listen was given: when that ends it stops accepting, closes every connection — each
// with its Closed event — and then closes Events().
type Listener struct {
	addr     string
	ln       net.Listener
	resolve  HelloResolver
	launcher LauncherResolver
	timeout  time.Duration
	log      *slog.Logger
	events   *eventQueue
	mu       sync.Mutex
	conns    map[claim.Token]*Conn
	// accepted is every connection not yet finished, the ones still in their hello included, so
	// the end of the listener can close them all.
	accepted map[net.Conn]struct{}
	// registered is closed and replaced on every registration, and closed for good when the
	// listener ends: Await's wake-up.
	registered chan struct{}
	closed     bool
	// launcherInstalled is closed and replaced by SetLauncherResolver, and closed for good when
	// the listener ends: the wake-up of every launcher hello parked for an acceptor, as
	// registered is Await's.
	launcherInstalled chan struct{}
	// launcherWait bounds that park, and launcherWaits counts the hellos parked since the last
	// acceptor was installed, so the installation reports the window in one line in place of the
	// line each of those hellos was refused with.
	launcherWait  time.Duration
	launcherWaits uint64
	// started is when the listener bound its address: the start of the window a launcher can
	// dial in before the runtime that accepts it exists.
	started time.Time
	// narrowed is the daemon's stop begun (Narrow): no child shim's hello is answered any more.
	narrowed bool
	// registrations numbers the connections in the order they were registered (Conn.Sequence).
	registrations uint64
	lockOuts      map[claim.Token]*lockOut
	lockOutEnds   map[claim.Token]lockOutEnd
	clock         Clock
	alerts        *fleetalert.Writer

	wg sync.WaitGroup
}

// Listen binds addr — "unix:///<absolute path>" or "tcp://<host>:<port>" — or takes it from
// opts.Listen, and serves it until ctx ends.
//
// A unix path whose socket a dead listener left behind (a daemon killed before it could unlink)
// is taken over; one a live listener still serves, or a path that is not a socket, is refused.
func Listen(ctx context.Context, addr string, resolve HelloResolver, opts Options) (*Listener, error) {
	if opts.RPCTimeout <= 0 {
		return nil, fmt.Errorf("worker stream: the RPC timeout must be positive, got %s", opts.RPCTimeout)
	}
	network, address, err := parseAddr(addr)
	if err != nil {
		return nil, err
	}
	var ln net.Listener
	if opts.Listen != nil {
		ln, err = opts.Listen(network, address)
	} else {
		ln, err = listen(network, address, opts.RPCTimeout)
	}
	if err != nil {
		return nil, fmt.Errorf("worker stream %s is unavailable: %w", addr, err)
	}
	// Right after the bind, and before anything can dial it: under a pane user the socket is the
	// group's, 0660, since a shim running as that user connects to it and the socket the kernel
	// made belongs to the daemon's own group alone. A socket is the one path the daemon gives a
	// group that cannot be opened, so the two changes are made by its name under a descriptor of
	// the directory it stands in, opened following no symlink at any step: that directory is the
	// daemon's own `<state_dir>`, 0710, which the pane user passes through and cannot write, so
	// no name in it is that user's to swap (paneuser.Modes.Apply).
	if network == "unix" {
		if err := opts.Modes.Apply(address, opts.Modes.Socket()); err != nil {
			ln.Close()
			return nil, fmt.Errorf("worker stream %s: %w", addr, err)
		}
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	launcherWait := opts.LauncherWait
	if launcherWait <= 0 {
		launcherWait = defaultLauncherWait
	}
	var clock Clock = wallClock{}
	if opts.Clock != nil {
		clock = opts.Clock
	}
	l := &Listener{
		addr:              network + "://" + ln.Addr().String(),
		ln:                ln,
		resolve:           resolve,
		timeout:           opts.RPCTimeout,
		log:               log,
		events:            newEventQueue(),
		conns:             map[claim.Token]*Conn{},
		accepted:          map[net.Conn]struct{}{},
		registered:        make(chan struct{}),
		launcherInstalled: make(chan struct{}),
		launcherWait:      launcherWait,
		started:           time.Now(),
		lockOuts:          map[claim.Token]*lockOut{},
		lockOutEnds:       map[claim.Token]lockOutEnd{},
		clock:             clock,
		alerts:            opts.Alerts,
	}
	if opts.Alerts != nil {
		opts.Alerts.CloseEnded(fleetalert.NewerProcessRefused, func(string) bool { return false })
	}
	l.wg.Add(1)
	go l.accept()
	context.AfterFunc(ctx, l.shutdown)
	return l, nil
}

// Addr is the address a shim dials: the one Listen was given, with the port the kernel chose
// when it was asked for port 0.
func (l *Listener) Addr() string { return l.addr }

// Events is every agent fact the stream observes, in order per connection, and closes once the
// listener has ended and every connection's Closed has been delivered. The consumer ranges over
// it until it closes.
func (l *Listener) Events() <-chan Event { return l.events.out }

// Drain queues a Drained for token behind every event already queued, and returns what its
// consumer closes once it has handled the events of token before the mark. An event a connection
// queues after the call — a frame still in the socket, or read and not yet queued — comes after the
// mark. A listener that has ended queues nothing more, so its answer is closed at once.
func (l *Listener) Drain(token claim.Token) <-chan struct{} {
	done := make(chan struct{})
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		close(done)
		return done
	}
	l.events.push(Drained{Claim: token, Done: done})
	return done
}

// Pass queues a Passed behind every event already queued, and returns what its consumer closes
// once it has taken every event before the mark. A connection's frames are queued as it reads
// them, and before its requests fail with ErrClosed and before Conn stops answering it (serve), so
// a mark queued after either comes behind every frame that connection sent. A listener that has
// ended queues nothing more, so its answer is closed at once.
func (l *Listener) Pass() <-chan struct{} {
	done := make(chan struct{})
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		close(done)
		return done
	}
	l.events.push(Passed{Done: done})
	return done
}

// SetLauncherResolver registers the issue-pod runtime's launcher acceptor after that runtime has
// been constructed and its informer caches have synced. A launcher that dials before that waits
// for this call rather than being refused, so the window costs it no reconnects.
//
// The window is reported here, once, and only when a hello actually waited in it: an acceptor
// installed on a boot no launcher dialled early explains nothing an operator needs, and this line
// exists to stand in for the refusals it replaced, which is how long the listener served without
// an acceptor and how many hellos that cost.
func (l *Listener) SetLauncherResolver(resolver LauncherResolver) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		// The listener has ended: its waiters are already released and its channel is closed for
		// good, and no further hello is answered.
		return
	}
	l.launcher = resolver
	close(l.launcherInstalled)
	l.launcherInstalled = make(chan struct{})
	if l.launcherWaits > 0 {
		l.log.Info("worker-stream: the launcher acceptor is installed; launcher hellos waited for it",
			"without", time.Since(l.started).Round(time.Millisecond), "hellos", l.launcherWaits)
		l.launcherWaits = 0
	}
}

// Conn is the claim's live connection, if it has one. A claim with none — not connected yet, or
// gone — is an ordinary state, not an error.
func (l *Listener) Conn(c claim.Token) (runtime.Conn, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	conn, ok := l.conns[c]
	if !ok {
		return nil, false
	}
	return conn, true
}

// Await is the claim's connection: at once if it is registered, else when its shim's hello is
// accepted. It fails with ctx, or with ErrListenerClosed once the listener has ended.
func (l *Listener) Await(ctx context.Context, c claim.Token) (runtime.Conn, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil, ErrListenerClosed
		}
		if conn, ok := l.conns[c]; ok {
			l.mu.Unlock()
			return conn, nil
		}
		registered := l.registered
		l.mu.Unlock()
		select {
		case <-registered:
		case <-ctx.Done():
			return nil, fmt.Errorf("worker-stream: %s did not connect: %w", c, ctx.Err())
		}
	}
}

// parseAddr splits a listener address into what net.Listen takes.
func parseAddr(addr string) (network, address string, err error) {
	if path, ok := strings.CutPrefix(addr, "unix://"); ok {
		if !filepath.IsAbs(path) {
			return "", "", fmt.Errorf("worker stream address %q: a unix socket is named by an absolute path, unix:///<path>", addr)
		}
		return "unix", path, nil
	}
	if hostPort, ok := strings.CutPrefix(addr, "tcp://"); ok {
		_, port, err := net.SplitHostPort(hostPort)
		if err == nil {
			_, err = strconv.ParseUint(port, 10, 16)
		}
		if err != nil {
			return "", "", fmt.Errorf("worker stream address %q: want tcp://<host>:<port>: %w", addr, err)
		}
		return "tcp", hostPort, nil
	}
	return "", "", fmt.Errorf("worker stream address %q is neither unix:///<path> nor tcp://<host>:<port>", addr)
}

// listen binds the address, taking over a unix socket file no listener serves any more.
func listen(network, address string, probeTimeout time.Duration) (net.Listener, error) {
	ln, err := net.Listen(network, address)
	if err == nil || network != "unix" || !errors.Is(err, syscall.EADDRINUSE) {
		return ln, err
	}
	if info, statErr := os.Lstat(address); statErr != nil || info.Mode()&os.ModeSocket == 0 {
		return nil, err
	}
	probe, dialErr := net.DialTimeout("unix", address, probeTimeout)
	if dialErr == nil {
		probe.Close()
		return nil, fmt.Errorf("%w: another listener is serving it", err)
	}
	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return nil, err
	}
	if err := os.Remove(address); err != nil {
		return nil, err
	}
	return net.Listen(network, address)
}

// accept hands every connection to its own goroutine until the listener closes. An accept that
// fails for want of a descriptor or an interrupted call is retried with net/http's backoff — 5 ms
// doubling to a second — over the same class of error (syscall.Errno.Temporary); anything else
// means the listener is broken, and is logged as the end of accepting.
func (l *Listener) accept() {
	defer l.wg.Done()
	var delay time.Duration
	for {
		nc, err := l.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || l.isClosed() {
				return
			}
			var errno syscall.Errno
			if !errors.As(err, &errno) || !errno.Temporary() {
				l.log.Error("worker-stream: the listener stopped accepting", "address", l.addr, "error", err)
				return
			}
			delay = min(max(2*delay, 5*time.Millisecond), time.Second)
			l.log.Warn("worker-stream: accept failed; retrying", "address", l.addr, "error", err, "delay", delay)
			time.Sleep(delay)
			continue
		}
		delay = 0
		l.tune(nc)
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			nc.Close()
			continue
		}
		l.accepted[nc] = struct{}{}
		l.wg.Add(1)
		l.mu.Unlock()
		go l.serve(nc)
	}
}

// serve is one connection's life: its hello, then — if the hello is accepted — its stream until
// either side ends it.
func (l *Listener) serve(nc net.Conn) {
	defer l.wg.Done()
	defer func() {
		l.mu.Lock()
		delete(l.accepted, nc)
		l.mu.Unlock()
		nc.Close()
	}()
	// Sized so a hello of MaxHelloBytes and its newline fit, and one byte more without a newline
	// does not: the bound the shipped listener applies before its first newline
	// (worker-stream-listener.ts:11-13). The frames after the hello are read through the same
	// buffer, so bytes that followed the hello in its own write are not lost.
	src := bufio.NewReaderSize(nc, shimwire.MaxHelloBytes+1)
	conn, launcher, refused := l.hello(nc, src)
	if conn == nil && launcher == nil {
		if refused.reason != "" {
			l.log.Warn("worker-stream: rejected hello ("+refused.reason+")", refused.attrs...)
		}
		return
	}
	if launcher != nil {
		launcher.ServeLauncher(nc, src, shimwire.NewWriter(nc))
		return
	}
	conn.read(src)
	// Finished first, so a consumer that reads this connection's Closed finds every request on
	// it already failing; then, under the lock registration takes, the Closed is queued ahead of
	// the Hello of any connection that replaces it — no other connection can hold the claim
	// while this one is registered.
	conn.finish()
	l.mu.Lock()
	l.events.push(Closed{Claim: conn.claim, Generation: conn.generation})
	delete(l.conns, conn.claim)
	l.endLockOut(conn.claim)
	l.mu.Unlock()
}

type refusal struct {
	reason string
	attrs  []any
}

func because(reason string, attrs ...any) refusal { return refusal{reason: reason, attrs: attrs} }

// hello reads and judges the connection's first line. It returns a registered child shim
// connection, an independent launcher handler, or the reason it refused — empty when there is
// nothing to say: the peer went away, the listener is ending, or a child shim's boot token could
// not be resolved, which is no refusal and is logged here (worker-stream-listener.ts:107-173).
func (l *Listener) hello(nc net.Conn, src *bufio.Reader) (*Conn, LauncherHandler, refusal) {
	// The instant the hello's own read deadline falls, kept because a launcher hello that waits
	// for an acceptor is bounded by it too: a parked hello never outlives the deadline the
	// connection carrying it was given.
	deadline := time.Now().Add(l.timeout)
	if err := nc.SetReadDeadline(deadline); err != nil {
		return nil, nil, refusal{}
	}
	line, err := src.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, nil, because("hello too long")
	case errors.Is(err, os.ErrDeadlineExceeded) && !l.isClosed():
		// The byte bound never fires on silence, and a connection that never finishes its hello
		// would hold its descriptor for ever (worker-stream-listener.ts:54-57).
		return nil, nil, because("hello timeout")
	case err != nil:
		return nil, nil, refusal{}
	}
	line = bytes.TrimSpace(line)
	if !json.Valid(line) {
		return nil, nil, because("not json")
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return nil, nil, because("malformed hello")
	}
	if launcherHello, ok := frame.(shimwire.LauncherHello); ok {
		if err := launcherHello.Validate(); err != nil {
			return nil, nil, because("malformed launcher hello")
		}
		resolver, reason := l.awaitLauncherResolver(deadline)
		if resolver == nil {
			return nil, nil, because(reason)
		}
		handler, ack, reason := resolver(launcherHello)
		if handler == nil {
			if reason == "" {
				reason = "launcher refused"
			}
			return nil, nil, because(reason)
		}
		if err := nc.SetReadDeadline(time.Time{}); err != nil {
			return nil, nil, because("connection closed before launcher_hello_ack")
		}
		if err := shimwire.NewWriter(nc).WriteFrame(ack); err != nil {
			return nil, nil, because("connection closed before launcher_hello_ack")
		}
		return nil, handler, refusal{}
	}
	var hello shimwire.Hello2
	switch f := frame.(type) {
	case shimwire.Hello2:
		hello = f
	case shimwire.Hello:
		// The shim that sent it predates DaemonAPIVersion 8 (hello2): the worker image or the pane's
		// legion binary is older than this daemon. The image probe refuses such an image at boot; a
		// pane's shim is this daemon's own binary. Either way the fix is the newer build, named here.
		return nil, nil, because("hello v1: the shim predates hello2 (daemon API contract 8); rebuild the worker image or the pane's legion binary from this daemon's commit")
	default:
		return nil, nil, because("malformed hello")
	}
	if hello.Validate() != nil {
		return nil, nil, because("malformed hello")
	}
	if l.isNarrowed() {
		// The daemon is stopping: the shim keeps what its agent says and redials the next daemon.
		return nil, nil, refusal{}
	}
	token, generation, stale, known, err := l.resolve(hello.BootToken)
	switch {
	case l.isNarrowed():
		// The stop began while the token was resolved, and whatever the resolver answered (an error,
		// a hold the stop released, a generation since replaced) is the stop's, not the shim's.
		l.log.Info("worker-stream: the daemon's stop began while a hello's boot token was resolved; the shim redials the next daemon")
		return nil, nil, refusal{}
	case err != nil:
		l.log.Warn("worker-stream: could not resolve a hello's boot token; the shim redials", "error", err)
		return nil, nil, refusal{}
	case !known:
		// An unknown token can mean a restored database or the wrong daemon, not a stale worker.
		return nil, nil, because("unknown boot token")
	case stale:
		l.tellToStop(nc)
		return nil, nil, because("stale worker generation", l.generationAttrs(token, generation)...)
	}
	conn, reason := l.register(nc, token, generation, hello)
	return conn, nil, reason
}

// The resolver can wait out the daemon's restore well past the hello's read deadline, so the stop
// frame gets a write budget of its own.
func (l *Listener) tellToStop(nc net.Conn) {
	if err := nc.SetWriteDeadline(time.Now().Add(l.timeout)); err != nil {
		return
	}
	if err := shimwire.NewWriter(nc).WriteFrame(shimwire.Shutdown{}); err != nil {
		l.log.Warn("worker-stream: could not tell a shim of a generation its claim has left to stop", "error", err)
	}
}

func (l *Listener) generationAttrs(token claim.Token, generation uint64) []any {
	attrs := []any{"claim", token, "generation", generation}
	l.mu.Lock()
	defer l.mu.Unlock()
	if bound, ok := l.conns[token]; ok {
		attrs = append(attrs, "boundGeneration", bound.generation)
	}
	return attrs
}

// awaitLauncherResolver is the launcher acceptor: the one the pod runtime has installed, else the
// one it installs while this hello waits, which is the boot window the launcher used to spend
// reconnecting a second apart. The wait ends three ways: the acceptor arrives (SetLauncherResolver
// closes the channel this parks on, as a registration closes Await's); the listener ends, so no
// parked hello holds its goroutine past Listen's context, and there is nothing to say to a peer a
// stopping daemon is closing anyway; or the bound falls — the earlier of the listener's launcher
// wait and the hello's own read deadline — which is the named refusal the launcher reconnects on.
func (l *Listener) awaitLauncherResolver(deadline time.Time) (LauncherResolver, string) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, ""
	}
	if resolver := l.launcher; resolver != nil {
		l.mu.Unlock()
		return resolver, ""
	}
	// Counted once for this hello, however its wait ends: this count, not a line per refusal, is
	// what the acceptor's installation reports.
	l.launcherWaits++
	installed := l.launcherInstalled
	l.mu.Unlock()

	bound := time.Now().Add(l.launcherWait)
	if deadline.Before(bound) {
		bound = deadline
	}
	timer := time.NewTimer(time.Until(bound))
	defer timer.Stop()
	for {
		select {
		case <-installed:
		case <-timer.C:
			return nil, "launcher acceptor unavailable"
		}
		l.mu.Lock()
		resolver, closed := l.launcher, l.closed
		installed = l.launcherInstalled
		l.mu.Unlock()
		if closed {
			return nil, ""
		}
		if resolver != nil {
			return resolver, ""
		}
	}
}

// register binds the claim to this connection, unless a live connection already holds it — the
// shim of a pane that has not died is not displaced by a second dial. A claim whose connection
// has closed is free again, which is the reconnect case. The Hello event carries the agent-secrets
// identity hello names, and the connection keeps whether hello said that its shim counts its
// launch's calls (Conn.ModelTotals).
func (l *Listener) register(nc net.Conn, token claim.Token, generation uint64, hello shimwire.Hello2) (*Conn, refusal) {
	var identity *AgentSecretsIdentity
	if hello.AgentSecrets != nil {
		identity = &AgentSecretsIdentity{Thumbprint: hello.AgentSecrets.Thumbprint, PodToken: hello.AgentSecrets.PodToken}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.narrowed {
		return nil, refusal{}
	}
	if bound, already := l.conns[token]; already {
		return nil, l.refuseBound(bound, token, generation)
	}
	if err := nc.SetReadDeadline(time.Time{}); err != nil {
		return nil, because("connection closed before hello_ack", "claim", token, "generation", generation)
	}
	conn := newConn(nc, token, generation, l.timeout, l.log, l.events)
	l.registrations++
	conn.seq, conn.modelTotals = l.registrations, hello.ModelTotals
	// The ack is written before the connection is registered, so it reaches the shim ahead of any
	// frame a caller sends the moment Conn or Await returns it — a shim drops every line that
	// precedes its hello_ack (worker-shim.ts:492-497). The lock is held across the write because
	// it cannot wait on the peer: a fresh connection's send buffer is empty, and a write that
	// fails means the connection is already gone (worker-stream-listener.ts:88-94).
	if err := conn.writer.WriteFrame(shimwire.HelloAck{}); err != nil {
		return nil, because("connection closed before hello_ack", "claim", token, "generation", generation)
	}
	l.conns[token] = conn
	l.events.push(Hello{Claim: token, Generation: generation, AgentSecrets: identity})
	close(l.registered)
	l.registered = make(chan struct{})
	return conn, refusal{}
}

func (l *Listener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

func (l *Listener) isNarrowed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.narrowed
}

// Narrow is the start of the daemon's stop, before the listener's own end: from now on no child
// shim's hello is answered, and every child shim connection whose claim keep does not name is
// closed, each with its Closed event. A shim whose connection is gone keeps what its agent says
// in its backlog and replays it to the next daemon; a connection left open would take frames a
// stopping daemon no longer acts on. keep names the claims whose decisions the stop lets finish,
// which send their process's shutdown frame over that connection. A launcher's hello is still
// answered and its connections stay open: a suspension the stop lets finish waits on its
// launcher's report.
func (l *Listener) Narrow(keep func(claim.Token) bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.narrowed = true
	for token, conn := range l.conns {
		if !keep(token) {
			_ = conn.nc.Close()
		}
	}
}

// shutdown is the end of the listener's context: no more accepts (closing a unix listener
// unlinks its socket), every connection closed, every waiter released — a claim's Await and a
// launcher hello parked for the acceptor alike — and, once every connection's reader has
// returned and queued its Closed, the end of Events().
func (l *Listener) shutdown() {
	l.mu.Lock()
	l.closed = true
	close(l.registered)
	close(l.launcherInstalled)
	l.ln.Close()
	for nc := range l.accepted {
		nc.Close()
	}
	l.mu.Unlock()
	l.wg.Wait()
	l.events.close()
}
