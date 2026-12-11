package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProfilerListensOnLoopbackOnly(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, stop := startProfiler(ctx, 0, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if addr == "" {
		t.Fatal("profiler did not start")
	}
	defer stop()

	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("http://" + addr + "/debug/pprof/")
	if err != nil {
		t.Fatalf("GET profiler index: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close profiler response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET profiler index: status %d, want 200", response.StatusCode)
	}
	response, err = client.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("GET root: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close root response: %v", err)
	}
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("GET root: status %d, want 404", response.StatusCode)
	}

	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("interface addresses: %v", err)
	}
	var ip net.IP
	for _, address := range addresses {
		candidate, _, err := net.ParseCIDR(address.String())
		if err == nil && candidate.To4() != nil && !candidate.IsLoopback() && !candidate.IsUnspecified() {
			ip = candidate
			break
		}
	}
	if ip == nil {
		t.Fatal("host has no non-loopback IPv4 address to test profiler isolation")
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), port), 5*time.Second)
	if err == nil {
		if err := conn.Close(); err != nil {
			t.Errorf("close non-loopback connection: %v", err)
		}
		t.Fatalf("profiler accepted a connection to non-loopback address %s", ip)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("dial non-loopback %s: %v; want connection refused", ip, err)
	}

	stop()
	conn, err = net.DialTimeout("tcp", addr, 5*time.Second)
	if err == nil {
		if err := conn.Close(); err != nil {
			t.Errorf("close connection after stop: %v", err)
		}
		t.Fatal("profiler accepted a connection after stop")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("dial after stop: %v; want connection refused", err)
	}
}

func TestProfilerBindFailureIsLogged(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close occupied listener: %v", err)
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	var logs bytes.Buffer
	addr, stop := startProfiler(context.Background(), port, slog.New(slog.NewTextHandler(&logs, nil)), nil)
	defer stop()
	if addr != "" {
		t.Fatalf("profiler started on occupied port: %s", addr)
	}
	if text := logs.String(); !strings.Contains(text, "ERROR") || !strings.Contains(text, "127.0.0.1:"+strconv.Itoa(port)) {
		t.Fatalf("bind failure log %q does not name the address at ERROR", text)
	}
}

func TestProfilerStopsOnContextCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	addr, stop := startProfiler(ctx, 0, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	defer stop()
	if addr == "" {
		cancel()
		t.Fatal("profiler did not start")
	}
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if errors.Is(err, syscall.ECONNREFUSED) {
			return
		}
		if err == nil {
			if err := conn.Close(); err != nil {
				t.Errorf("close profiler connection: %v", err)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("profiler still listening after cancellation: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProfilerDoesNotUseDefaultMux(t *testing.T) {
	// Not parallel: it temporarily replaces http.DefaultServeMux for the sentinel control.
	previous := http.DefaultServeMux
	http.DefaultServeMux = http.NewServeMux()
	t.Cleanup(func() { http.DefaultServeMux = previous })
	http.DefaultServeMux.HandleFunc("/sentinel", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	control := httptest.NewRecorder()
	http.DefaultServeMux.ServeHTTP(control, httptest.NewRequest(http.MethodGet, "/sentinel", nil))
	if control.Code != http.StatusNoContent {
		t.Fatal("default mux sentinel did not respond")
	}
	addr, stop := startProfiler(context.Background(), 0, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	defer stop()
	if addr == "" {
		t.Fatal("profiler did not start")
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	resp, err := client.Get("http://" + addr + "/sentinel")
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("profiler exposed the default mux sentinel: %d", resp.StatusCode)
	}
}

func TestDefaultProfilerConflictLogsOnce(t *testing.T) {
	t.Parallel()
	available, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	workerPort := available.Addr().(*net.TCPAddr).Port
	if err := available.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		port, worker int
	}{
		{"worker", workerPort, workerPort},
		{"overflow", 65536, 65533},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			addr, stop := startConfiguredProfiler(context.Background(), tc.port, tc.worker, slog.New(slog.NewTextHandler(&logs, nil)), nil)
			defer stop()
			if addr != "" {
				t.Fatalf("profiler bound %q for invalid default", addr)
			}
			if got := strings.Count(logs.String(), "level=ERROR"); got != 1 {
				t.Fatalf("got %d error logs, want one: %s", got, logs.String())
			}
		})
	}
}
