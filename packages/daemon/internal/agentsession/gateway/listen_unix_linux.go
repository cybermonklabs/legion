//go:build linux

package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// ServeUnix serves the local socket, naming each connection by its peer alone: a process in a
// session's cgroup is that session's tool, and any other process is the person its uid maps to.
func (g *Gateway) ServeUnix(ctx context.Context, ln *net.UnixListener) error {
	if len(g.opts.PeerUsers) == 0 {
		return errors.New("gateway: a local socket needs peer users")
	}
	mode, err := probePeerMode()
	if err != nil {
		return fmt.Errorf("gateway: %w", err)
	}
	probe, err := newPeerProbe(mode, g.opts.PeerCgroupRoot, g.opts.PeerSessions)
	if err != nil {
		return err
	}
	acceptor, err := newUnixAcceptor(ln)
	if err != nil {
		return err
	}
	g.opts.Logger.Info("gateway: serving the local socket", "address", ln.Addr().String(), "peer_mode", mode.String())
	return g.acceptLoop(ctx, acceptor, nil, func() (net.Conn, identify, error) {
		conn, bound, err := acceptor.next()
		if err != nil {
			return nil, nil, err
		}
		return conn, func(ctx context.Context) (event.Actor, string, error) {
			peer, err := probe.inspect(ctx, conn, bound)
			if err != nil {
				return event.Actor{}, "", err
			}
			return unixPeerActor(peer, g.opts.PeerUsers)
		}, nil
	})
}

// unixAcceptor accepts with accept4 on the listener's nonblocking descriptor, reading the clock
// right before each call, so the time it returns precedes the call that took the connection and
// no wait comes between them. A net.Listener's own descriptor offers no such read, so it works on
// a duplicate that the runtime's poller watches.
type unixAcceptor struct {
	ln     *net.UnixListener
	file   *os.File
	raw    syscall.RawConn
	now    func() (unix.Timespec, error)
	accept func(fd int) (int, error)
}

func newUnixAcceptor(ln *net.UnixListener) (unixAcceptor, error) {
	file, err := ln.File()
	if err != nil {
		return unixAcceptor{}, fmt.Errorf("gateway: take the local socket's descriptor: %w", err)
	}
	raw, err := file.SyscallConn()
	if err != nil {
		_ = file.Close()
		return unixAcceptor{}, fmt.Errorf("gateway: read the local socket: %w", err)
	}
	return unixAcceptor{ln: ln, file: file, raw: raw, now: bootTime, accept: accept4}, nil
}

// Close ends the acceptor and the listener it serves.
func (a unixAcceptor) Close() error {
	return errors.Join(a.file.Close(), a.ln.Close())
}

func bootTime() (unix.Timespec, error) {
	var t unix.Timespec
	err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &t)
	return t, err
}

func accept4(fd int) (int, error) {
	nfd, _, err := unix.Accept4(fd, unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC)
	return nfd, err
}

func (a unixAcceptor) next() (*net.UnixConn, unix.Timespec, error) {
	var (
		nfd   = -1
		bound unix.Timespec
		opErr error
	)
	if err := a.raw.Read(func(fd uintptr) bool {
		for {
			if bound, opErr = a.now(); opErr != nil {
				return true
			}
			nfd, opErr = a.accept(int(fd))
			switch {
			case errors.Is(opErr, unix.EINTR), errors.Is(opErr, unix.ECONNABORTED):
				continue
			case errors.Is(opErr, unix.EAGAIN):
				return false
			}
			return true
		}
	}); err != nil {
		return nil, unix.Timespec{}, err
	}
	if opErr != nil {
		return nil, unix.Timespec{}, os.NewSyscallError("accept4", opErr)
	}
	f := os.NewFile(uintptr(nfd), "acp-peer")
	defer f.Close()
	conn, err := net.FileConn(f)
	if err != nil {
		return nil, unix.Timespec{}, err
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, unix.Timespec{}, errors.New("gateway: the local socket accepted a connection that is not a Unix one")
	}
	return uc, bound, nil
}
