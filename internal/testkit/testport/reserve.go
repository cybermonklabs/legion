//go:build unix

package testport

import (
	"fmt"
	"syscall"
)

func Reserve(addr syscall.Sockaddr, setup ...func(fd int) error) (int, int, error) {
	family := syscall.AF_INET
	if _, ok := addr.(*syscall.SockaddrInet6); ok {
		family = syscall.AF_INET6
	}
	syscall.ForkLock.RLock()
	sock, err := syscall.Socket(family, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err == nil {
		syscall.CloseOnExec(sock)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return -1, 0, fmt.Errorf("testport: make a reservation's socket: %w", err)
	}
	port, err := bindReservation(sock, addr, setup)
	if err != nil {
		_ = syscall.Close(sock)
		return -1, 0, err
	}
	return sock, port, nil
}

func bindReservation(sock int, addr syscall.Sockaddr, setup []func(fd int) error) (int, error) {
	for _, option := range setup {
		if err := option(sock); err != nil {
			return 0, fmt.Errorf("testport: set up a reservation's socket: %w", err)
		}
	}
	if err := syscall.SetsockoptInt(sock, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return 0, fmt.Errorf("testport: set SO_REUSEADDR on a reservation: %w", err)
	}
	if err := syscall.Bind(sock, addr); err != nil {
		return 0, fmt.Errorf("testport: bind a reservation: %w", err)
	}
	name, err := syscall.Getsockname(sock)
	if err != nil {
		return 0, fmt.Errorf("testport: read a reservation's port: %w", err)
	}
	switch bound := name.(type) {
	case *syscall.SockaddrInet4:
		return bound.Port, nil
	case *syscall.SockaddrInet6:
		return bound.Port, nil
	}
	return 0, fmt.Errorf("testport: a reservation is bound to %T, not a TCP address", name)
}
