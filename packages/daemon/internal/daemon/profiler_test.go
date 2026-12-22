package daemon

import (
	"bytes"
	"context"
	wirebinary "encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestProfilerListensOnLoopbackOnly(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	d := startDaemonLogging(t, testConfig(t), fakeRuntime(fake.NewRuntime(), &built{}),
		slog.New(slog.NewJSONHandler(logs, nil)))
	listen := loggedMessages(t, logs.String(), "profiler: listening")
	if len(listen) != 1 {
		t.Fatalf("daemon logged %d profiler listeners, want one", len(listen))
	}
	addr, _ := listen[0]["address"].(string)
	if got := bootField(t, logs.String(), "profiler"); got != addr {
		t.Fatalf("profiler address in startup status = %q, want %q", got, addr)
	}

	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	if !t.Run("listener_addresses", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("checking the test process's TCP listeners requires Linux procfs")
		}
		assertProfilerLoopbackListeners(t, port)
	}) {
		return
	}
	loopbackAddr := net.JoinHostPort("127.0.0.1", port)

	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	response, err := client.Get("http://" + loopbackAddr + "/debug/pprof/")
	if err != nil {
		t.Fatalf("GET profiler index: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close profiler response: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET profiler index: status %d, want 200", response.StatusCode)
	}
	response, err = client.Get("http://" + loopbackAddr + "/")
	if err != nil {
		t.Fatalf("GET root: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatalf("close root response: %v", err)
	}
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("GET root: status %d, want 404", response.StatusCode)
	}

	d.stop()
	conn, err := net.DialTimeout("tcp", loopbackAddr, 5*time.Second)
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

func assertProfilerLoopbackListeners(t *testing.T, port string) {
	t.Helper()
	wantPort, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		t.Fatalf("parse profiler port %q: %v", port, err)
	}

	// The TCP tables cover the whole network namespace. Join on socket inode
	// to check only listeners held open by this test process.
	const fdDir = "/proc/self/fd"
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		t.Fatal(err)
	}
	owned := make(map[string]bool)
	for _, entry := range entries {
		link, err := os.Readlink(fdDir + "/" + entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue // The directory read or another test closed this descriptor.
		}
		if err != nil {
			t.Fatal(err)
		}
		if inode, ok := strings.CutPrefix(link, "socket:["); ok && strings.HasSuffix(inode, "]") {
			owned[strings.TrimSuffix(inode, "]")] = true
		}
	}

	count := 0
	for _, path := range []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		header, rows, _ := strings.Cut(string(data), "\n")
		if fields := strings.Fields(header); len(fields) == 0 || fields[0] != "sl" {
			t.Fatalf("%s: missing TCP table header", path)
		}
		for line := range strings.Lines(rows) {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			if len(fields) < 10 {
				t.Fatalf("%s: malformed TCP row %q", path, strings.TrimSpace(line))
			}
			if fields[3] != "0A" || !owned[fields[9]] { // TCP_LISTEN and socket inode
				continue
			}
			ipHex, portHex, _ := strings.Cut(fields[1], ":")
			localPort, err := strconv.ParseUint(portHex, 16, 16)
			if err != nil {
				t.Fatalf("%s: parse local port in %q: %v", path, fields[1], err)
			}
			if localPort != wantPort {
				continue
			}
			raw, err := hex.DecodeString(ipHex)
			if err != nil || (len(raw) != net.IPv4len && len(raw) != net.IPv6len) {
				t.Fatalf("%s: invalid local address %q", path, fields[1])
			}
			// Procfs prints each 32-bit address word in host byte order.
			for i := 0; i < len(raw); i += 4 {
				word := raw[i : i+4]
				wirebinary.NativeEndian.PutUint32(word, wirebinary.BigEndian.Uint32(word))
			}
			count++
			if ip := net.IP(raw).String(); len(raw) != net.IPv4len || ip != "127.0.0.1" {
				t.Fatalf("profiler listener %s is not bound to 127.0.0.1", net.JoinHostPort(ip, port))
			}
		}
	}
	if count != 1 {
		t.Fatalf("found %d TCP listeners owned by the test process on profiler port %s, want one", count, port)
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

func TestInvalidProfilerPortLogsOnce(t *testing.T) {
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
				t.Fatalf("profiler bound %q for an invalid port", addr)
			}
			if got := strings.Count(logs.String(), "level=ERROR"); got != 1 {
				t.Fatalf("got %d error logs, want one: %s", got, logs.String())
			}
		})
	}
}
