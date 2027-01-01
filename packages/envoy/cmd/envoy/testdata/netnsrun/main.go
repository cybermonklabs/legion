//go:build linux

// Command netnsrun runs a command inside the network namespace that its parent made for it. It
// brings the loopback interface up, refuses to run when the namespace holds another interface or a
// route to 192.0.2.1, and forwards each -forward ADDRESS=SOCKET pair: it listens on the loopback
// ADDRESS and joins each connection to the Unix SOCKET, which its parent serves outside the
// namespace. The parent passes CAP_NET_ADMIN as an ambient capability; netnsrun clears it before the
// command starts. With -check it prints what it found. A failure of netnsrun itself exits 125 with a
// line that starts "netnsrun: ".
//
//	netnsrun [-check] [-forward 127.0.0.1:PORT=/path/to.sock]... -- command [argument...]
package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	check, forwards, command, err := parse(os.Args[1:])
	if err != nil {
		fail("netnsrun: %v", err)
	}
	if err := loopbackUp(); err != nil {
		fail("netnsrun: UNKNOWN: bring the loopback interface up: %v", err)
	}
	found, err := noRoute()
	if err != nil {
		fail("netnsrun: UNKNOWN: %v", err)
	}
	if check {
		fmt.Println(found)
	}
	for address, socket := range forwards {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			fail("netnsrun: listen on %s: %v", address, err)
		}
		go serve(listener, socket)
	}
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); errno != 0 {
		fail("netnsrun: clear the ambient capabilities: %v", errno)
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var exited *exec.ExitError
	switch {
	case errors.As(err, &exited):
		os.Exit(exited.ExitCode())
	case err != nil:
		fail("netnsrun: run %s: %v", command[0], err)
	}
}

const (
	prCapAmbient         = 47
	prCapAmbientClearAll = 4
)

func parse(args []string) (bool, map[string]string, []string, error) {
	check := false
	forwards := map[string]string{}
	for len(args) > 0 && args[0] != "--" {
		switch {
		case args[0] == "-check":
			check, args = true, args[1:]
			continue
		case args[0] != "-forward" || len(args) < 2:
			return false, nil, nil, fmt.Errorf("want -check, -forward ADDRESS=SOCKET or --, got %q", args[0])
		}
		address, socket, ok := strings.Cut(args[1], "=")
		if !ok {
			return false, nil, nil, fmt.Errorf("-forward %q has no =", args[1])
		}
		forwards[address] = socket
		args = args[2:]
	}
	if len(args) < 2 {
		return false, nil, nil, errors.New("no command after --")
	}
	return check, forwards, args[1:], nil
}

func loopbackUp() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var request [40]byte
	copy(request[:], "lo")
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&request[0]))); errno != 0 {
		return errno
	}
	flags := (*uint16)(unsafe.Pointer(&request[syscall.IFNAMSIZ]))
	*flags |= syscall.IFF_UP
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&request[0]))); errno != 0 {
		return errno
	}
	return nil
}

// noRoute checks that the loopback interface is the namespace's only interface that is up (a new
// namespace can also hold tunnel devices such as sit0, which are down) and that it has no route to
// 192.0.2.1.
func noRoute() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", fmt.Errorf("list the interfaces: %w", err)
	}
	var names, up []string
	for _, iface := range interfaces {
		names = append(names, iface.Name)
		if iface.Flags&net.FlagUp != 0 {
			up = append(up, iface.Name)
		}
	}
	if len(up) != 1 || up[0] != "lo" {
		return "", fmt.Errorf("the namespace has the interfaces %q up, not lo alone", up)
	}
	conn, err := net.DialTimeout("tcp", "192.0.2.1:9", 2*time.Second)
	if err == nil {
		_ = conn.Close()
		return "", errors.New("a dial of 192.0.2.1:9 connected, so the namespace has a route")
	}
	if !errors.Is(err, syscall.ENETUNREACH) {
		return "", fmt.Errorf("a dial of 192.0.2.1:9 failed with %v, not network is unreachable", err)
	}
	return fmt.Sprintf("network namespace: interfaces %q, of which %q up; a dial of 192.0.2.1:9: %v", names, up, err), nil
}

func serve(listener net.Listener, socket string) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			upstream, err := net.Dial("unix", socket)
			if err != nil {
				return
			}
			defer upstream.Close()
			done := make(chan struct{})
			go func() {
				_, _ = io.Copy(upstream, conn)
				if unix, ok := upstream.(*net.UnixConn); ok {
					_ = unix.CloseWrite()
				}
				close(done)
			}()
			_, _ = io.Copy(conn, upstream)
			<-done
		}()
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(125)
}
