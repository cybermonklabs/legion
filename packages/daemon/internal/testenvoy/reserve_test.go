package testenvoy

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestAReservedPortTakesAServerAndItsRestartAndNoOtherSocketBetween(t *testing.T) {
	t.Parallel()
	port := ReservePort(t)
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	server, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("a server's first bind of %s: %v", address, err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	for _, other := range []struct {
		name   string
		family int
		addr   syscall.Sockaddr
	}{
		{"127.0.0.1", syscall.AF_INET, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}},
		{"::", syscall.AF_INET6, &syscall.SockaddrInet6{Port: port}},
	} {
		fd, err := syscall.Socket(other.family, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
		if err != nil {
			t.Fatal(err)
		}
		err = syscall.Bind(fd, other.addr)
		_ = syscall.Close(fd)
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Errorf("plain bind of %s:%d while stopped = %v, want EADDRINUSE", other.name, port, err)
		}
	}
	conn, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err == nil {
		_ = conn.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("dial of %s while stopped = %v, want ECONNREFUSED", address, err)
	}
	server, err = net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("a server's restart bind of %s: %v", address, err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTheReservationsCheckReadsAMissingAutobindSettingAsZero(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	setting := func(name, value string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, row := range []struct {
		name, path string
		refused    bool
	}{
		{"absent", filepath.Join(dir, "absent"), false},
		{"zero", setting("zero", "0\n"), false},
		{"one", setting("one", "1\n"), true},
		{"other-nonzero", setting("two", "2\n"), true},
		{"malformed", setting("malformed", "not-a-number\n"), true},
		{"unreadable", dir, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := autobindReuseOff(row.path)
			if (err != nil) != row.refused {
				t.Fatalf("setting at %s: %v, want refusal %t", row.path, err, row.refused)
			}
		})
	}
}
