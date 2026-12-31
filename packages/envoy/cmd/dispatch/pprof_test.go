package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const defaultMuxSentinel = "/debug/pprof-default-mux-sentinel"

var registerDefaultMuxSentinel = sync.OnceFunc(func() {
	http.HandleFunc(defaultMuxSentinel, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
})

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
	registerDefaultMuxSentinel()
	for _, path := range []string{"/healthz", defaultMuxSentinel, "/debug/pprof/symbol"} {
		if response, err := http.Get("http://" + bound.String() + path); err != nil || response.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s on the pprof listener = %v, %v; want 404", path, response, err)
		} else {
			response.Body.Close()
		}
	}

	cancel()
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

func TestPprofStopsReadingALargeRequestBody(t *testing.T) {
	t.Parallel()
	form := strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n" + strings.Repeat("a", 1<<20) + "\r\n--b--\r\n")
	request := httptest.NewRequest(http.MethodPost, "/debug/pprof/heap", form)
	request.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	answer := httptest.NewRecorder()
	pprofHandler().ServeHTTP(answer, request)
	if read := form.Size() - int64(form.Len()); read > pprofBodyLimit+1 {
		t.Errorf("the pprof listener read %d bytes of a form of %d, want no more than the limit of %d and the byte past it", read, form.Size(), pprofBodyLimit)
	}
	if answer.Code != http.StatusOK || answer.Body.Len() == 0 {
		t.Errorf("the pprof listener answered the heap profile with %d and %d bytes, want 200 and a profile", answer.Code, answer.Body.Len())
	}
}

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
