package heldport

import (
	"net"
	"strconv"
	"syscall"
	"testing"
)

func HeldPortSocket(port int) string {
	return "@legion-envoy-held-port-" + strconv.Itoa(port)
}

func HoldPort(t testing.TB) *net.TCPListener {
	t.Helper()
	held, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("hold a loopback port: %v", err)
	}
	socket := HeldPortSocket(held.Addr().(*net.TCPAddr).Port)
	server, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		_ = held.Close()
		t.Fatalf("serve the held port on %s: %v", socket, err)
	}
	raw, err := held.SyscallConn()
	if err != nil {
		_ = server.Close()
		_ = held.Close()
		t.Fatalf("read the held socket's descriptor: %v", err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		for {
			conn, err := server.AcceptUnix()
			if err != nil {
				return
			}
			_ = raw.Control(func(fd uintptr) {
				_, _, _ = conn.WriteMsgUnix([]byte{0}, syscall.UnixRights(int(fd)), nil)
			})
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-served
		_ = held.Close()
	})
	return held
}
