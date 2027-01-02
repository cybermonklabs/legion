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
	launcher          LauncherResolver
	timeout           time.Duration
	log               *slog.Logger
	mu                sync.Mutex
	accepted          map[net.Conn]struct{}
	closed            bool
	shut              chan struct{}
	launcherInstalled chan struct{}
	launcherWait      time.Duration
	launcherWaits     uint64
	started           time.Time

	wg sync.WaitGroup
}

// Listen shares the API listener for secure WebSockets so no second socket must be exposed.
func Listen(ctx context.Context, addr string, opts Options) (*Listener, error) {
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
		timeout:           opts.RPCTimeout,
		log:               log,
		accepted:          map[net.Conn]struct{}{},
		shut:              make(chan struct{}),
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

// Closed is closed once the listener has shut down: from then on no worker and no launcher can connect through it.
func (l *Listener) Closed() <-chan struct{} { return l.shut }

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
	launcher, reason := l.hello(nc, src)
	if launcher == nil {
		if reason != "" {
			l.log.Warn("worker-stream: rejected hello (" + reason + ")")
		}
		return
	}
	launcher.ServeLauncher(nc, src, shimwire.NewWriter(nc))
}

func (l *Listener) hello(nc net.Conn, src *bufio.Reader) (LauncherHandler, string) {
	deadline := time.Now().Add(l.timeout)
	if err := nc.SetReadDeadline(deadline); err != nil {
		return nil, ""
	}
	line, err := src.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, "hello too long"
	case errors.Is(err, os.ErrDeadlineExceeded) && !l.isClosed():
		return nil, "hello timeout"
	case err != nil:
		return nil, ""
	}
	line = bytes.TrimSpace(line)
	if !json.Valid(line) {
		return nil, "not json"
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return nil, "malformed hello"
	}
	launcherHello, ok := frame.(shimwire.LauncherHello)
	if !ok {
		return nil, "not the hello of a launcher: the daemon speaks to an agent only through its launcher"
	}
	if err := launcherHello.Validate(); err != nil {
		return nil, "malformed launcher hello"
	}
	resolver, reason := l.awaitLauncherResolver(deadline)
	if resolver == nil {
		return nil, reason
	}
	handler, ack, reason := resolver(launcherHello)
	if handler == nil {
		if reason == "" {
			reason = "launcher refused"
		}
		return nil, reason
	}
	if err := nc.SetReadDeadline(time.Time{}); err != nil {
		return nil, "connection closed before launcher_hello_ack"
	}
	if err := shimwire.NewWriter(nc).WriteFrame(ack); err != nil {
		return nil, "connection closed before launcher_hello_ack"
	}
	return handler, ""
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

func (l *Listener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

func (l *Listener) shutdown() {
	l.mu.Lock()
	l.closed = true
	close(l.launcherInstalled)
	if l.ln != nil {
		l.ln.Close()
	}
	for nc := range l.accepted {
		nc.Close()
	}
	close(l.shut)
	l.mu.Unlock()
	l.wg.Wait()
}
