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

type Options struct {
	RPCTimeout   time.Duration
	LauncherWait time.Duration
	Log          *slog.Logger
	Listen       func(network, address string) (net.Listener, error)
	Modes        paneuser.Modes
}

type Listener struct {
	addr              string
	ln                net.Listener
	resolve           HelloResolver
	launcher          LauncherResolver
	actorBootstrap    ActorBootstrap
	timeout           time.Duration
	log               *slog.Logger
	events            *eventQueue
	mu                sync.Mutex
	conns             map[claim.Token]*Conn
	accepted          map[net.Conn]struct{}
	registered        chan struct{}
	closed            bool
	launcherInstalled chan struct{}
	launcherWait      time.Duration
	launcherWaits     uint64
	started           time.Time
	narrowed          bool
	registrations     uint64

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
		launcherInstalled: make(chan struct{}),
		launcherWait:      launcherWait,
		started:           time.Now(),
	}
	if ln != nil {
		l.wg.Add(1)
		go l.accept()
	}
	context.AfterFunc(ctx, l.shutdown)
	return l, nil
}

func (l *Listener) Addr() string { return l.addr }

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

type ActorBootstrap func(context.Context, shimwire.ActorBootstrap) (shimwire.ActorBootstrapAck, error)

// SetActorBootstrap enables the one-shot first frame only on the actor's TLS endpoint.
func (l *Listener) SetActorBootstrap(bootstrap ActorBootstrap) error {
	if bootstrap == nil || !strings.HasPrefix(l.addr, "wss://") {
		return errors.New("actor bootstrap requires a WSS worker stream and a registrar")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ErrListenerClosed
	}
	l.actorBootstrap = bootstrap
	return nil
}

func (l *Listener) bootstrapActor(nc net.Conn, bootstrap ActorBootstrap, f shimwire.ActorBootstrap) string {
	if bootstrap == nil || f.Validate() != nil {
		return "actor bootstrap refused"
	}
	// The first-frame read is tightly bounded. After it is authenticated by
	// the stored token, the volume cleanup Job has its separate bounded wait.
	ctx, cancel := context.WithTimeout(context.Background(), 170*time.Second)
	defer cancel()
	ack, err := bootstrap(ctx, f)
	if err != nil || ack.BindingID == "" || ack.LauncherGeneration <= 0 {
		return "actor bootstrap refused"
	}
	if err := nc.SetWriteDeadline(time.Now().Add(l.timeout)); err != nil || shimwire.NewWriter(nc).WriteFrame(ack) != nil {
		return "connection closed before actor_bootstrap_ack"
	}
	return ""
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

func (l *Listener) HasGeneration(token claim.Token, generation uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	conn := l.conns[token]
	return !l.closed && conn != nil && conn.generation == generation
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
	conn.read(src)
	conn.finish()
	l.mu.Lock()
	l.events.push(Closed{Claim: conn.claim})
	delete(l.conns, conn.claim)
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
	l.mu.Lock()
	bootstrap := l.actorBootstrap
	l.mu.Unlock()
	if f, ok := frame.(shimwire.ActorBootstrap); ok {
		// A successful acknowledgement is the only response this connection gets,
		// even if the peer already sent another frame.
		return nil, nil, l.bootstrapActor(nc, bootstrap, f)
	}
	if launcherHello, ok := frame.(shimwire.LauncherHello); ok {
		if bootstrap != nil && launcherHello.Proof == "" {
			return nil, nil, "actor launcher proof required"
		}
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
	conn, reason := l.register(nc, token, generation, hello)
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

func (l *Listener) register(nc net.Conn, token claim.Token, generation uint64, hello shimwire.Hello2) (*Conn, string) {
	var identity *AgentSecretsIdentity
	if hello.AgentSecrets != nil {
		identity = &AgentSecretsIdentity{Thumbprint: hello.AgentSecrets.Thumbprint, PodToken: hello.AgentSecrets.PodToken}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.narrowed {
		return nil, ""
	}
	if _, bound := l.conns[token]; bound {
		return nil, "already bound to a live stream"
	}
	if err := nc.SetReadDeadline(time.Time{}); err != nil {
		return nil, "connection closed before hello_ack"
	}
	conn := newConn(nc, token, l.timeout, l.log, l.events)
	l.registrations++
	conn.seq, conn.generation, conn.modelTotals = l.registrations, generation, hello.ModelTotals
	if err := conn.writer.WriteFrame(shimwire.HelloAck{}); err != nil {
		return nil, "connection closed before hello_ack"
	}
	l.conns[token] = conn
	l.events.push(Hello{Claim: token, Generation: generation, AgentSecrets: identity})
	close(l.registered)
	l.registered = make(chan struct{})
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
	l.mu.Lock()
	defer l.mu.Unlock()
	l.narrowed = true
	for token, conn := range l.conns {
		if !keep(token) {
			_ = conn.nc.Close()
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
	for nc := range l.accepted {
		nc.Close()
	}
	l.mu.Unlock()
	l.wg.Wait()
	l.events.close()
}
