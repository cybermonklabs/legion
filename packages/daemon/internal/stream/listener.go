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
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

var _ runtime.Conns = (*Listener)(nil)

var ErrListenerClosed = errors.New("worker stream listener closed")

type HelloResolver func(bootToken string) (c claim.Token, generation uint64, stale bool, ok bool, err error)

type LauncherResolver func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string)

type LauncherHandler interface {
	ServeLauncher(net.Conn, *bufio.Reader, *shimwire.Writer)
}

const defaultLauncherWait = 30 * time.Second

type HelloBinding func(context.Context, string, claim.Token, uint64, func()) (valid func() bool, release func(), permit *runtime.HelloPermit)

type Options struct {
	RPCTimeout   time.Duration
	LauncherWait time.Duration
	Log          *slog.Logger
	Listen       func(network, address string) (net.Listener, error)
	Modes        paneuser.Modes

	AwaitHarness                  func(string) *runtime.HelloPermit
	BindHello                     HelloBinding
	RecordTaskScopeEnd            func(context.Context, claim.Token, uint64, int) error
	NegotiateModelTotalsOnConnect bool
}

type Listener struct {
	addr              string
	ln                net.Listener
	resolve           HelloResolver
	launcher          LauncherResolver
	timeout           time.Duration
	log               *slog.Logger
	events            *eventQueue
	mu                sync.Mutex
	conns             map[claim.Token]*Conn
	opening           map[claim.Token]*runtime.HelloPermit
	publication       sync.RWMutex
	accepted          map[net.Conn]struct{}
	registered        chan struct{}
	closed            bool
	shut              chan struct{}
	launcherInstalled chan struct{}
	launcherWait      time.Duration
	launcherWaits     uint64
	started           time.Time
	narrowed          bool
	registrations     uint64

	awaitHarness                  func(string) *runtime.HelloPermit
	bindHello                     HelloBinding
	recordTaskScopeEnd            func(context.Context, claim.Token, uint64, int) error
	negotiateModelTotalsOnConnect bool

	wg sync.WaitGroup
}

// Listen shares the API listener for secure WebSockets so no second socket must be exposed.
func Listen(ctx context.Context, addr string, resolve HelloResolver, opts Options) (*Listener, error) {
	if opts.RPCTimeout <= 0 {
		return nil, fmt.Errorf("worker stream: the RPC timeout must be positive, got %s", opts.RPCTimeout)
	}
	network, address, err := parseAddr(addr)
	if err != nil {
		return nil, err
	}
	var ln net.Listener
	if network != "wss" {
		if opts.Listen != nil {
			ln, err = opts.Listen(network, address)
		} else {
			ln, err = listen(network, address, opts.RPCTimeout)
		}
		if err != nil {
			return nil, fmt.Errorf("worker stream %s is unavailable: %w", addr, err)
		}
		addr = network + "://" + ln.Addr().String()
	}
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
	l := &Listener{
		addr:              addr,
		ln:                ln,
		resolve:           resolve,
		timeout:           opts.RPCTimeout,
		log:               log,
		events:            newEventQueue(),
		conns:             map[claim.Token]*Conn{},
		accepted:          map[net.Conn]struct{}{},
		registered:        make(chan struct{}),
		shut:              make(chan struct{}),
		launcherInstalled: make(chan struct{}),
		launcherWait:      launcherWait,
		started:           time.Now(),

		awaitHarness:                  opts.AwaitHarness,
		bindHello:                     opts.BindHello,
		recordTaskScopeEnd:            opts.RecordTaskScopeEnd,
		negotiateModelTotalsOnConnect: opts.NegotiateModelTotalsOnConnect,
	}
	if ln != nil {
		l.wg.Add(1)
		go l.accept()
	}
	context.AfterFunc(ctx, l.shutdown)
	return l, nil
}

func (l *Listener) Addr() string { return l.addr }

// Closed is closed once the listener has shut down: from then on no worker and no launcher can connect through it.
func (l *Listener) Closed() <-chan struct{} { return l.shut }

func (l *Listener) Events() <-chan Event { return l.events.out }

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

func (l *Listener) SetLauncherResolver(resolver LauncherResolver) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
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

// SocketPermit identifies the installed or opening connection. An ordinary
// launch can publish its first locator while the acknowledgment is in flight.
func (l *Listener) SocketPermit(token claim.Token) *runtime.HelloPermit {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := l.conns[token]; c != nil {
		return c.permit
	}
	return l.opening[token]
}

func (l *Listener) Conn(c claim.Token) (runtime.Conn, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	conn, ok := l.conns[c]
	if !ok {
		return nil, false
	}
	return conn, true
}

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
	if strings.HasPrefix(addr, "wss://") {
		return "wss", addr, transport.ValidateAddress(addr)
	}
	return "", "", fmt.Errorf("worker stream address %q must be unix:///<path>, tcp://<host>:<port> or wss://<host>:<port>"+transport.Path, addr)
}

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
		if l.trackOrClose(nc) {
			go l.serve(nc)
		}
	}
}

func (l *Listener) trackOrClose(nc net.Conn) bool {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		nc.Close()
		return false
	}
	l.accepted[nc] = struct{}{}
	l.wg.Add(1)
	l.mu.Unlock()
	return true
}

func (l *Listener) serve(nc net.Conn) {
	defer l.wg.Done()
	defer func() {
		l.mu.Lock()
		delete(l.accepted, nc)
		l.mu.Unlock()
		nc.Close()
	}()
	src := bufio.NewReaderSize(nc, shimwire.MaxHelloBytes+1)
	conn, launcher, reason := l.hello(nc, src)
	if conn == nil && launcher == nil {
		if reason != "" {
			l.log.Warn("worker-stream: rejected hello (" + reason + ")")
		}
		return
	}
	if launcher != nil {
		launcher.ServeLauncher(nc, src, shimwire.NewWriter(nc))
		return
	}
	if l.negotiateModelTotalsOnConnect && conn.modelTotals {
		l.wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
			defer cancel()
			if err := conn.Negotiate(ctx); err != nil {
				l.log.Debug("worker-stream: initial model totals negotiation did not finish", "claim", conn.claim, "error", err)
			}
		})
	}
	conn.read(src)
	if conn.releaseHello != nil {
		conn.releaseHello()
	}
	conn.finish()
	l.mu.Lock()
	if l.conns[conn.claim] == conn {
		l.events.push(Closed{Claim: conn.claim})
		delete(l.conns, conn.claim)
	}
	l.mu.Unlock()
}

func (l *Listener) hello(nc net.Conn, src *bufio.Reader) (*Conn, LauncherHandler, string) {
	deadline := time.Now().Add(l.timeout)
	if err := nc.SetReadDeadline(deadline); err != nil {
		return nil, nil, ""
	}
	line, err := src.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, nil, "hello too long"
	case errors.Is(err, os.ErrDeadlineExceeded) && !l.isClosed():
		return nil, nil, "hello timeout"
	case err != nil:
		return nil, nil, ""
	}
	line = bytes.TrimSpace(line)
	if !json.Valid(line) {
		return nil, nil, "not json"
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return nil, nil, "malformed hello"
	}
	if launcherHello, ok := frame.(shimwire.LauncherHello); ok {
		if err := launcherHello.Validate(); err != nil {
			return nil, nil, "malformed launcher hello"
		}
		resolver, reason := l.awaitLauncherResolver(deadline)
		if resolver == nil {
			return nil, nil, reason
		}
		handler, ack, reason := resolver(launcherHello)
		if handler == nil {
			if reason == "" {
				reason = "launcher refused"
			}
			return nil, nil, reason
		}
		if err := nc.SetReadDeadline(time.Time{}); err != nil {
			return nil, nil, "connection closed before launcher_hello_ack"
		}
		if err := shimwire.NewWriter(nc).WriteFrame(ack); err != nil {
			return nil, nil, "connection closed before launcher_hello_ack"
		}
		return nil, handler, ""
	}
	var hello shimwire.Hello2
	switch f := frame.(type) {
	case shimwire.Hello2:
		hello = f
	case shimwire.Hello:
		return nil, nil, "hello v1: the shim predates hello2 (daemon API contract 8); rebuild the worker image or the pane's legion binary from this daemon's commit"
	default:
		return nil, nil, "malformed hello"
	}
	if hello.Validate() != nil {
		return nil, nil, "malformed hello"
	}
	if l.isNarrowed() {
		return nil, nil, ""
	}
	token, generation, stale, known, err := l.resolve(hello.BootToken)
	if !known && !stale && errors.Is(err, runtime.ErrHarnessUnconfirmed) && l.awaitHarness != nil {
		if p := l.awaitHarness(hello.BootToken); p != nil {
			return nil, nil, l.acknowledgeReadiness(nc, p, deadline)
		}
	}
	switch {
	case l.isNarrowed():
		l.log.Info("worker-stream: the daemon's stop began while a hello's boot token was resolved; the shim redials the next daemon")
		return nil, nil, ""
	case err != nil:
		l.log.Warn("worker-stream: could not resolve a hello's boot token; the shim redials", "error", err)
		return nil, nil, ""
	case !known:
		return nil, nil, "unknown boot token"
	case stale:
		return nil, nil, "stale worker generation"
	}
	var permit *runtime.HelloPermit
	var valid func() bool
	var release func()
	if l.bindHello != nil {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		valid, release, permit = l.bindHello(ctx, hello.BootToken, token, generation, func() { _ = nc.Close() })
		if valid == nil || release == nil {
			return nil, nil, "missing stream authorization"
		}
	}
	conn, reason := l.register(nc, token, generation, hello, valid, release, permit, deadline)
	if conn == nil && release != nil {
		release()
	}
	return conn, nil, reason
}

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

// Let the authenticated client start its retained executable. Nothing on this
// manager's final state revokes the observation and forces normal resolution
// on the next connection. Only this session is held during the bounded write.
func (l *Listener) acknowledgeReadiness(nc net.Conn, p *runtime.HelloPermit, deadline time.Time) string {
	if p.Revoked == nil || nc.SetWriteDeadline(deadline) != nil {
		return "unavailable during readiness"
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	acknowledged := false
	if !p.UseContext(ctx, p.Claim, p.Generation, func() {
		l.publication.RLock()
		defer l.publication.RUnlock()
		l.mu.Lock()
		available := !l.closed && !l.narrowed && l.conns[p.Claim] == nil
		l.mu.Unlock()
		if available {
			acknowledged = shimwire.NewWriter(nc).WriteFrame(shimwire.HelloAck{TurnEndAcks: true}) == nil
		}
	}) || !acknowledged {
		return "readiness acknowledgement failed"
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-p.Revoked.Done():
	case <-timer.C:
	}
	return ""
}

func (l *Listener) register(nc net.Conn, token claim.Token, generation uint64, hello shimwire.Hello2, valid func() bool, release func(), permit *runtime.HelloPermit, deadline time.Time) (*Conn, string) {
	var identity *AgentSecretsIdentity
	if hello.AgentSecrets != nil {
		identity = &AgentSecretsIdentity{Thumbprint: hello.AgentSecrets.Thumbprint, PodToken: hello.AgentSecrets.PodToken}
	}
	// Reserve just this claim. Neither the listener lock nor a call back
	// into the owner through valid may span admitted socket I/O.
	l.mu.Lock()
	if l.closed || l.narrowed {
		l.mu.Unlock()
		return nil, ""
	}
	_, opening := l.opening[token]
	if old := l.conns[token]; !opening && old != nil && old.permit.Displaced() {
		// The revocation callback closes only the old socket. Its reader
		// checks pointer identity before removing an installed connection.
		delete(l.conns, token)
		l.events.push(Closed{Claim: token})
	}
	if _, bound := l.conns[token]; bound || opening {
		l.mu.Unlock()
		return nil, "already bound to a live stream"
	}
	if l.opening == nil {
		l.opening = make(map[claim.Token]*runtime.HelloPermit)
	}
	l.opening[token] = permit
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		if l.opening[token] == permit {
			delete(l.opening, token)
		}
		l.mu.Unlock()
	}()
	if err := nc.SetReadDeadline(time.Time{}); err != nil {
		return nil, "connection closed before hello_ack"
	}
	conn := newConn(nc, token, l.timeout, l.log, l.events)
	conn.recordTaskScopeEnd = l.recordTaskScopeEnd
	guarded := permit != nil && permit.Open != nil
	if !guarded && valid != nil && !valid() {
		return nil, "stream authorization expired before acknowledgment"
	}
	var writeErr error
	installed := false
	install := func() {
		// Narrow either sees this connection installed or prevents the first
		// acknowledgment byte. Concurrent claims share the read side only.
		l.publication.RLock()
		defer l.publication.RUnlock()
		if l.isNarrowed() || l.isClosed() {
			return
		}
		if writeErr = nc.SetWriteDeadline(deadline); writeErr != nil {
			return
		}
		if writeErr = shimwire.NewWriter(nc).WriteFrame(shimwire.HelloAck{RecordTaskScopeEnd: l.recordTaskScopeEnd != nil, TurnEndAcks: true}); writeErr != nil {
			return
		}
		// Incumbents have no launcher lock. Check serving ownership again
		// after the acknowledgment and before publishing the connection.
		if permit != nil && permit.Publish != nil {
			if !permit.Publish() {
				return
			}
		} else if (permit == nil || permit.Incumbent) && valid != nil && !valid() {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.closed || l.narrowed {
			return
		}
		l.registrations++
		conn.seq, conn.generation, conn.modelTotals = l.registrations, generation, hello.ModelTotals
		if release != nil {
			conn.releaseHello = sync.OnceFunc(release)
		}
		conn.permit = permit
		l.conns[token] = conn
		delete(l.opening, token)
		l.events.push(Hello{Claim: token, Generation: generation, AgentSecrets: identity, TurnEnds: hello.TurnEnds, Permit: permit})
		close(l.registered)
		l.registered = make(chan struct{})
		installed = true
	}
	var admitted bool
	if guarded {
		admitted = permit.Open(install)
	} else {
		admitted = permit.Use(token, generation, install)
	}
	if !admitted {
		if installed {
			// The acknowledgment and installation already happened. Retire
			// the exact socket and let serve perform its normal removal.
			conn.closeSocket()
			return conn, ""
		}
		return nil, "launcher revoked before registration"
	}
	if writeErr != nil {
		return nil, "connection closed before hello_ack"
	}
	if !installed {
		return nil, "stream authorization expired before acknowledgment"
	}
	return conn, ""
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

func (l *Listener) Narrow(keep func(claim.Token) bool) {
	l.publication.Lock()
	l.mu.Lock()
	l.narrowed = true
	installed := make([]*Conn, 0, len(l.conns))
	for _, conn := range l.conns {
		installed = append(installed, conn)
	}
	l.mu.Unlock()
	l.publication.Unlock()
	// No ordinary registration can follow this snapshot. Run external
	// callbacks without holding either listener lock or an owner gate.
	for _, conn := range installed {
		if !keep(conn.claim) {
			conn.closeSocket()
		}
	}
}

func (l *Listener) shutdown() {
	l.mu.Lock()
	l.closed = true
	close(l.registered)
	close(l.launcherInstalled)
	if l.ln != nil {
		l.ln.Close()
	}
	// Release installed sockets outside the listener lock. Admission may
	// itself be checking the listener, and the reader can finish concurrently.
	releases := make([]func(), 0, len(l.conns))
	for _, c := range l.conns {
		if c.releaseHello != nil {
			releases = append(releases, c.releaseHello)
		}
	}
	pending := make([]net.Conn, 0, len(l.accepted))
	for nc := range l.accepted {
		pending = append(pending, nc)
	}
	close(l.shut)
	l.mu.Unlock()
	for _, release := range releases {
		release()
	}
	for _, nc := range pending {
		_ = nc.Close()
	}
	l.wg.Wait()
	l.events.close()
}
