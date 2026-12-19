package testenvoy

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
)

const autobindReuseSetting = "/proc/sys/net/ipv4/ip_autobind_reuse"

// ReservePort keeps a non-listening dual-stack SO_REUSEADDR socket bound until cleanup.
// Go servers can bind beside it, including after a restart, but plain binds and ephemeral
// allocations cannot take the port. With no server listening, dials are refused.
// Linux's ip_autobind_reuse must stay off for outbound connections to skip bound ports.
// Kernels predating that setting and gVisor omit its file and keep the reservation.
func ReservePort(t testing.TB) int {
	t.Helper()
	if err := autobindReuseOff(autobindReuseSetting); err != nil {
		t.Fatalf("testenvoy: %v", err)
	}
	port, err := reserveDualStack(t)
	if err != nil {
		t.Fatalf("testenvoy: reserve a restart port: %v", err)
	}
	return port
}

func reserveDualStack(t testing.TB) (int, error) {
	// No child may inherit the descriptor between Socket and CloseOnExec.
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET6, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return 0, fmt.Errorf("make the reservation's socket: %w", err)
	}
	if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 0); err != nil {
		_ = syscall.Close(fd)
		return 0, fmt.Errorf("clear IPV6_V6ONLY on the reservation: %w", err)
	}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		_ = syscall.Close(fd)
		return 0, fmt.Errorf("set SO_REUSEADDR on the reservation: %w", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet6{}); err != nil {
		_ = syscall.Close(fd)
		return 0, fmt.Errorf("bind the reservation: %w", err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		_ = syscall.Close(fd)
		return 0, fmt.Errorf("read the reservation's port: %w", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	return name.(*syscall.SockaddrInet6).Port, nil
}

func autobindReuseOff(path string) error {
	value, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read net.ipv4.ip_autobind_reuse, which a port reservation depends on: %w", err)
	}
	if setting := strings.TrimSpace(string(value)); setting != "0" {
		return fmt.Errorf("net.ipv4.ip_autobind_reuse is %q; it must be 0 for a reserved port to be given to no other socket (ReservePort)", setting)
	}
	return nil
}
