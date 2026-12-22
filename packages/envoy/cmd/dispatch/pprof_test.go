package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// defaultMuxSentinel is a route on http.DefaultServeMux that the pprof listener must not serve.
// It is registered once per test binary, since DefaultServeMux refuses a pattern twice and a run
// with -count=N runs the test N times in one process.
const defaultMuxSentinel = "/debug/pprof-default-mux-sentinel"

var registerDefaultMuxSentinel = sync.OnceFunc(func() {
	http.HandleFunc(defaultMuxSentinel, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
})

// Unset or empty, DISPATCH_PPROF_PORT names no address, and startPprof listens on nothing.
func TestPprofUnsetStartsNoListener(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "  "} {
		addr, err := pprofAddress(envGetter(map[string]string{"DISPATCH_PPROF_PORT": value}))
		if err != nil || addr != "" {
			t.Fatalf("DISPATCH_PPROF_PORT=%q: pprofAddress = %q, %v; want no address", value, addr, err)
		}
	}
	bound, err := startPprof(context.Background(), "")
	if err != nil || bound != nil {
		t.Fatalf("startPprof with no address = %v, %v; want no listener", bound, err)
	}
}

// A valid port binds 127.0.0.1 alone, and nothing else: the address it names is the loopback
// one, whatever the port. 0 is the port the kernel chooses at the bind. Leading zeros are read, as
// every integer setting reads them (integerSetting), so 00 is 0.
func TestPprofAddressIsLoopbackOnly(t *testing.T) {
	t.Parallel()
	for port, want := range map[string]string{
		"0": "127.0.0.1:0", " 0 ": "127.0.0.1:0", "00": "127.0.0.1:0", "1": "127.0.0.1:1",
		"6060": "127.0.0.1:6060", "06060": "127.0.0.1:6060", "65535": "127.0.0.1:65535", " 6060 ": "127.0.0.1:6060",
	} {
		addr, err := pprofAddress(envGetter(map[string]string{"DISPATCH_PPROF_PORT": port}))
		if err != nil || addr != want {
			t.Errorf("DISPATCH_PPROF_PORT=%q: pprofAddress = %q, %v; want %q", port, addr, err, want)
		}
	}
}

// A value that is neither 0 nor a port 1-65535 refuses startup in the one refusal of an integer
// setting, naming the variable and the value.
func TestPprofInvalidPortRefusesStartup(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"65536", "-1", "-0", "+6060", "abc", "6060x", "127.0.0.1:6060", "18446744073709552616"} {
		want := fmt.Sprintf("DISPATCH_PPROF_PORT=%q (expected a port number 1-65535, or 0 for a port the kernel chooses)", value)
		if _, err := pprofAddress(envGetter(map[string]string{"DISPATCH_PPROF_PORT": value})); err == nil || err.Error() != want {
			t.Errorf("DISPATCH_PPROF_PORT=%q: err = %v; want %s", value, err, want)
		}
		refusedWith(t, map[string]string{"DISPATCH_PPROF_PORT": value}, want)
	}
}

// The listener serves the pprof index on 127.0.0.1 alone, from its own mux, and stops when the
// process's shutdown context ends. It binds port 0, so the kernel chooses a port no other program
// holds, and the address startPprof reports is the one it bound; the address DISPATCH_PPROF_PORT
// builds is TestPprofAddressIsLoopbackOnly's.
//
//nolint:paralleltest // it registers a handler on http.DefaultServeMux.
func TestPprofServesTheIndexOnLoopbackAndStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bound, err := startPprof(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp, ok := bound.(*net.TCPAddr)
	if !ok || !tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) || tcp.Port == 0 {
		t.Fatalf("bound address = %v; want 127.0.0.1 on the port the kernel chose", bound)
	}
	response, err := http.Get("http://" + bound.String() + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "goroutine") {
		t.Fatalf("GET /debug/pprof/ = %d %q; want the pprof index", response.StatusCode, body)
	}
	// Only the pprof routes, from a mux of its own: neither the server's routes nor anything on
	// http.DefaultServeMux (where importing net/http/pprof also registers the profiler) is here.
	registerDefaultMuxSentinel()
	for _, path := range []string{"/healthz", defaultMuxSentinel} {
		if response, err := http.Get("http://" + bound.String() + path); err != nil || response.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s on the pprof listener = %v, %v; want 404", path, response, err)
		} else {
			response.Body.Close()
		}
	}

	cancel()
	// Each dial waits under the shared wait's context, so a dial a loaded machine answers late is
	// waited for, and only a refusal reads as a listener that has stopped: any other answer, an
	// accepted connection included, is the reading the wait prints.
	dialing := testwait.Context(t)
	var dialer net.Dialer
	testwait.Until(t, "the pprof listener to refuse connections once the shutdown context ended", func() (string, bool) {
		conn, err := dialer.DialContext(dialing, "tcp", bound.String())
		if err == nil {
			_ = conn.Close()
			return "a dial was accepted", false
		}
		return err.Error(), errors.Is(err, syscall.ECONNREFUSED)
	})
}

// A port another process holds is a startup error naming the variable, never a silent skip.
func TestPprofPortInUseIsAnError(t *testing.T) {
	t.Parallel()
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := startPprof(context.Background(), held.Addr().String()); err == nil || !strings.Contains(err.Error(), "DISPATCH_PPROF_PORT") {
		t.Fatalf("startPprof on a held port: err = %v; want an error naming DISPATCH_PPROF_PORT", err)
	}
}
