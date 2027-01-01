package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
)

// relaysToHost reports whether run --stdio relays to the host's service: on a host a person runs
// it with no configuration and no database of their own, and the service is theirs to use.
func relaysToHost(stdio bool, dsnFile, configPath string) bool {
	return stdio && dsnFile == "" && configPath == ""
}

// runRelay joins stdin and stdout to the host service's socket. It waits out the tick it started
// in, so a gateway without SO_PEERPIDFD can see it started before the accept, and then makes
// itself not dumpable, so a tool running as the same person cannot trace it and speak through
// it. The wait comes first: a process that is not dumpable can no longer read its own
// /proc/self/auxv.
func runRelay(ctx context.Context, socket string, stdin io.Reader, stdout io.Writer) error {
	if err := gateway.WaitPastStartTick(ctx); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("make the relay untraceable: %w", err)
	}
	conn, err := dialHostService(ctx, socket)
	if err != nil {
		return err
	}
	return relay(conn, stdin, stdout)
}

func dialHostService(ctx context.Context, socket string) (*net.UnixConn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil, fmt.Errorf("no harness service listens on %s: run sudo legion-harness setup-host once", socket)
	}
	if err != nil {
		return nil, fmt.Errorf("reach the harness service: %w", err)
	}
	return conn.(*net.UnixConn), nil
}

// relay copies both ways until the service closes the connection. When stdin ends, the relay
// closes only its sending half, so the service can still answer what it was sent.
func relay(conn *net.UnixConn, stdin io.Reader, stdout io.Writer) error {
	defer conn.Close()
	sent := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, stdin)
		if cerr := conn.CloseWrite(); err == nil {
			err = cerr
		}
		sent <- err
	}()
	if _, err := io.Copy(stdout, conn); err != nil {
		return fmt.Errorf("relay the service's answers: %w", err)
	}
	select {
	case err := <-sent:
		if err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("relay to the service: %w", err)
		}
	default:
	}
	return nil
}
