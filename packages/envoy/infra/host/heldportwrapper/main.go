//go:build linux

// Command envoy-listener-heldport is the entrypoint of the image the envoy-infra live tests run
// (legion-envoy-smoke-heldport, which this directory's Dockerfile builds on top of the smoke
// image). It serves envoy-listener on the listening socket the test holds for the container's
// port, so the port the kernel chose for the test stays held from the moment the test opened it
// until the listener serves on it, through every start and restart Docker makes. Docker cannot pass
// a host descriptor into a container, so the wrapper fetches it.
//
// It reads PORT and connects to the abstract unix socket @legion-envoy-held-port-<PORT>, which the
// test serves (heldport.HoldPort). A container on the host's network shares the host's network
// namespace, and with it the abstract socket names. It receives one descriptor by SCM_RIGHTS,
// checks that it is a listening TCP socket (listenfd.Inspect), makes it descriptor 3 without
// close-on-exec, closes the copy it received, and executes the real listener in its own place with
// ENVOY_LISTEN_FD=3: /usr/local/libexec/envoy-listener, or the path in HELDPORT_WRAPPER_EXEC, which
// only this package's test sets. The listener adopts the socket close-on-exec and closes
// descriptor 3, so nothing it starts inherits it.
//
// Any failure exits 1 with a message naming the abstract socket, and Docker restarts the container
// (restart unless-stopped). No production image carries this wrapper.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/listenfd"
)

const (
	socketPrefix   = "@legion-envoy-held-port-"
	listenFD       = 3
	defaultTarget  = "/usr/local/libexec/envoy-listener"
	targetEnv      = "HELDPORT_WRAPPER_EXEC"
	receiveTimeout = 10 * time.Second
)

func main() {
	port := os.Getenv("PORT")
	if err := run(port); err != nil {
		fmt.Fprintf(os.Stderr, "envoy-listener-heldport: %s%s: %v\n", socketPrefix, port, err)
		os.Exit(1)
	}
}

func run(port string) error {
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("PORT=%q is not a port number 1-65535, which names the socket to ask", port)
	}
	fd, err := receive(socketPrefix+port, receiveTimeout)
	if err != nil {
		return err
	}
	if _, err := listenfd.Inspect("the descriptor received", strconv.Itoa(fd)); err != nil {
		_ = syscall.Close(fd)
		return err
	}
	if err := inheritAsListenFD(fd); err != nil {
		return err
	}
	target := os.Getenv(targetEnv)
	if target == "" {
		target = defaultTarget
	}
	if err := os.Setenv("ENVOY_LISTEN_FD", strconv.Itoa(listenFD)); err != nil {
		return err
	}
	err = syscall.Exec(target, append([]string{target}, os.Args[1:]...), os.Environ())
	return fmt.Errorf("execute %s: %w", target, err)
}

func receive(socket string, bound time.Duration) (int, error) {
	conn, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open a unix socket: %w", err)
	}
	defer syscall.Close(conn)
	if err := syscall.Connect(conn, &syscall.SockaddrUnix{Name: socket}); err != nil {
		return -1, fmt.Errorf("connect: %w (the test that holds the port serves this socket)", err)
	}
	data := make([]byte, 1)
	oob := make([]byte, syscall.CmsgSpace(4))
	oobn, flags, err := receiveBefore(conn, data, oob, time.Now().Add(bound))
	if err != nil {
		return -1, fmt.Errorf("receive the listening socket within %s: %w", bound, err)
	}
	messages, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return -1, fmt.Errorf("read what the server sent: %w", err)
	}
	var fds []int
	for _, message := range messages {
		if rights, err := syscall.ParseUnixRights(&message); err == nil {
			fds = append(fds, rights...)
		}
	}
	if len(fds) == 1 && flags&syscall.MSG_CTRUNC == 0 {
		return fds[0], nil
	}
	for _, fd := range fds {
		_ = syscall.Close(fd)
	}
	if flags&syscall.MSG_CTRUNC != 0 {
		return -1, errors.New("the server sent more than the one descriptor it should")
	}
	return -1, fmt.Errorf("the server sent %d descriptors, want exactly one", len(fds))
}

var boundTry func(timeout syscall.Timeval)

func receiveBefore(conn int, data, oob []byte, deadline time.Time) (oobn, flags int, err error) {
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return 0, 0, syscall.EAGAIN
		}
		timeout := syscall.NsecToTimeval(left.Nanoseconds())
		if err := syscall.SetsockoptTimeval(conn, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &timeout); err != nil {
			return 0, 0, fmt.Errorf("bound the receive: %w", err)
		}
		if boundTry != nil {
			boundTry(timeout)
		}
		_, oobn, flags, _, err = syscall.Recvmsg(conn, data, oob, syscall.MSG_CMSG_CLOEXEC)
		if !errors.Is(err, syscall.EINTR) {
			return oobn, flags, err
		}
	}
}

func inheritAsListenFD(fd int) error {
	if fd == listenFD {
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, 0); errno != 0 {
			return fmt.Errorf("clear close-on-exec on descriptor %d: %w", fd, errno)
		}
		return nil
	}
	if err := syscall.Dup3(fd, listenFD, 0); err != nil {
		_ = syscall.Close(fd)
		return fmt.Errorf("make the listening socket descriptor %d: %w", listenFD, err)
	}
	return syscall.Close(fd)
}
