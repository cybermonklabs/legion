package main

import (
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// listeningDescriptor opens a listening loopback socket and returns the number of a descriptor of
// its own, as MERGE_WINDOW_LISTEN_FD names an inherited one, with the socket's address: a raw
// descriptor no *os.File holds, so the worker's adoption closes it once and nothing closes it
// again. A test that does not hand it to the worker closes it itself (owned).
func listeningDescriptor(t *testing.T) (int, *net.TCPAddr) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	file, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	fd, err := syscall.Dup(int(file.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return fd, listener.Addr().(*net.TCPAddr)
}

// owned closes fd when the test ends, and names it as MERGE_WINDOW_LISTEN_FD does.
func owned(t *testing.T, fd int) string {
	t.Cleanup(func() { _ = syscall.Close(fd) })
	return strconv.Itoa(fd)
}

// environment is a lookup of values alone, as os.LookupEnv answers in a process holding them.
func environment(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, set := values[name]
		return value, set
	}
}

// With MERGE_WINDOW_LISTEN_FD the worker serves on the socket that names, at the socket's own
// address, and binds nothing; MERGE_WINDOW_LISTEN, where set, must name that address. Unset, it
// is handed no listener, and binds MERGE_WINDOW_LISTEN as before.
func TestTheWorkerServesOnTheSocketMergeWindowListenFDNames(t *testing.T) {
	t.Parallel()
	if listener, err := inheritedListener(environment(map[string]string{"MERGE_WINDOW_LISTEN": "127.0.0.1:0"})); listener != nil || err != nil {
		t.Fatalf("with no MERGE_WINDOW_LISTEN_FD the worker was handed %v, %v; want no listener, so it binds MERGE_WINDOW_LISTEN", listener, err)
	}
	for _, listen := range []string{"", "127.0.0.1:"} {
		fd, address := listeningDescriptor(t)
		values := map[string]string{"MERGE_WINDOW_LISTEN_FD": strconv.Itoa(fd)}
		if listen != "" {
			values["MERGE_WINDOW_LISTEN"] = listen + strconv.Itoa(address.Port)
		}
		listener, err := inheritedListener(environment(values))
		if err != nil {
			t.Fatalf("MERGE_WINDOW_LISTEN_FD=%d on %s with MERGE_WINDOW_LISTEN %q refused: %v", fd, address, values["MERGE_WINDOW_LISTEN"], err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		if got := listener.Addr().String(); got != address.String() {
			t.Errorf("the worker serves on %s, want the inherited socket's %s", got, address)
		}
		dialed, err := net.Dial("tcp", address.String())
		if err != nil {
			t.Fatalf("dial the inherited socket at %s: %v", address, err)
		}
		accepted, err := listener.Accept()
		if err != nil {
			t.Fatalf("accept on the inherited socket at %s: %v", address, err)
		}
		_ = accepted.Close()
		_ = dialed.Close()
	}
}

// A MERGE_WINDOW_LISTEN_FD that names no listening TCP socket, and a MERGE_WINDOW_LISTEN that
// names another address than the socket's, refuse the start, naming the variable, the socket and
// its address; nothing is bound in the socket's place.
func TestTheWorkerRefusesAMergeWindowListenFDItCannotServeOn(t *testing.T) {
	t.Parallel()
	notASocket, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = notASocket.Close() })
	file := strconv.Itoa(int(notASocket.Fd()))
	fd, address := listeningDescriptor(t)
	descriptor := owned(t, fd)
	other := strconv.Itoa(address.Port%65535 + 1)
	for _, row := range []struct {
		values  map[string]string
		refused []string
	}{
		{map[string]string{"MERGE_WINDOW_LISTEN_FD": file}, []string{"MERGE_WINDOW_LISTEN_FD=" + file}},
		{map[string]string{"MERGE_WINDOW_LISTEN_FD": "web"}, []string{`MERGE_WINDOW_LISTEN_FD="web"`}},
		{map[string]string{"MERGE_WINDOW_LISTEN_FD": descriptor, "MERGE_WINDOW_LISTEN": "127.0.0.1:" + other}, []string{"MERGE_WINDOW_LISTEN's port", "MERGE_WINDOW_LISTEN_FD=" + descriptor, address.String()}},
		{map[string]string{"MERGE_WINDOW_LISTEN_FD": descriptor, "MERGE_WINDOW_LISTEN": ":" + strconv.Itoa(address.Port)}, []string{"MERGE_WINDOW_LISTEN's host", "MERGE_WINDOW_LISTEN_FD=" + descriptor, address.String()}},
		{map[string]string{"MERGE_WINDOW_LISTEN_FD": descriptor, "MERGE_WINDOW_LISTEN": "localhost"}, []string{`MERGE_WINDOW_LISTEN="localhost"`, "MERGE_WINDOW_LISTEN_FD=" + descriptor}},
	} {
		listener, err := inheritedListener(environment(row.values))
		if err == nil {
			_ = listener.Close()
			t.Fatalf("%v was taken: want a refusal naming %v", row.values, row.refused)
		}
		for _, want := range row.refused {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v refused with %q, which does not name %q", row.values, err, want)
			}
		}
	}
}
