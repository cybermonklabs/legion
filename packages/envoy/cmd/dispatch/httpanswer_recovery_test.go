package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestHTTPServerRecoversEveryMount(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/answer", "/api/v2/answer", "/outside"} {
		for _, encoding := range []string{"", "gzip"} {
			t.Run(path+"/"+encoding, func(t *testing.T) {
				t.Parallel()
				logged := &logtest.Buffer{}
				logger := slog.New(slog.NewTextHandler(logged, nil))
				registry := metrics.New()
				mux := http.NewServeMux()
				mux.Handle(path, accesslog.HandlerOn(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", "9000")
					w.Header().Set("Content-Encoding", "gzip")
					w.Header().Set("ETag", "stale")
					w.Header().Set("X-Stale", "stale")
					panic(strings.Repeat("secret-panic-", 100))
				}), nil, logger, nil))
				mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
				server := httptest.NewUnstartedServer(nil)
				server.Config = newHTTPServer(mux, nil, httpanswer.Options{Metrics: registry, Logger: logger})
				server.Start()
				defer server.Close()
				if text := requireRecoveredPanic(t, server, path, encoding, logged, registry); !strings.Contains(text, "method=GET") || !strings.Contains(text, "route="+path) {
					t.Fatalf("panic diagnostic = %s", text)
				}
			})
		}
	}
}

func requireRecoveredPanic(t *testing.T, server *httptest.Server, path, encoding string, logged *logtest.Buffer, registry *metrics.Registry) string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept-Encoding", encoding)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	contentType, want := "application/json", `{"code":"INTERNAL","error":"internal server error"}`+"\n"
	if strings.HasPrefix(path, "/api/v2/") {
		contentType, want = apirefusal.ProblemContentType, `{"type":"`+dispatchwire.ProblemTypeBase+`#internal","title":"Internal Server Error","status":500,"detail":"internal server error","code":"INTERNAL","error":"internal server error"}`+"\n"
	}
	if err != nil || response.StatusCode != 500 || response.Header.Get("Content-Type") != contentType || string(body) != want {
		t.Fatalf("panic answer = %d %q %v", response.StatusCode, body, err)
	}
	for _, name := range []string{"Content-Encoding", "ETag", "X-Stale"} {
		if response.Header.Get(name) != "" {
			t.Errorf("stale %s = %q", name, response.Header.Get(name))
		}
	}
	rows := waitAnswerRows(t, logged)
	if len(rows) != 1 || !strings.Contains(rows[0], "status=500") || !strings.Contains(rows[0], "aborted=true") {
		t.Fatalf("access rows = %v", rows)
	}
	text := logged.String()
	requirePanicLine(t, text)
	if !strings.Contains(string(registry.Text(httpanswer.HandlerPanicsMetric)), `answer="500"} 1`) {
		t.Fatalf("panic counter = %s", registry.Text(httpanswer.HandlerPanicsMetric))
	}
	assertHTTPAnswerHealth(t, server)
	return text
}

func TestTheProductionServerCountsAPanicOnItsMetrics(t *testing.T) {
	t.Parallel()
	state := &startupState{met: metrics.New()}
	mux := http.NewServeMux()
	mux.Handle("/metrics", state.met.Handler())
	mux.HandleFunc("/panic", func(http.ResponseWriter, *http.Request) { panic("a handler's panic") })
	server := httptest.NewUnstartedServer(nil)
	server.Config = state.httpServer(mux, nil)
	server.Start()
	defer server.Close()
	for _, read := range []struct {
		path, want string
		status     int
	}{
		{"/panic", "internal server error", http.StatusInternalServerError},
		{"/metrics", httpanswer.HandlerPanicsMetric + `{answer="500"} 1`, http.StatusOK},
	} {
		response, err := server.Client().Get(server.URL + read.path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != read.status || !strings.Contains(string(body), read.want) {
			t.Fatalf("GET %s = %d %v, want %d with %q:\n%s", read.path, response.StatusCode, err, read.status, read.want, body)
		}
	}
}

func requirePanicLine(t *testing.T, logged string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, `msg="dispatch: a handler panicked"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "level=ERROR ") || !strings.Contains(lines[0], "stack=") {
		t.Fatalf("panic diagnostic lines = %q, want one at level=ERROR with its stack", lines)
	}
}

func assertHTTPAnswerHealth(t *testing.T, server *httptest.Server) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("next request = %d, want 200", response.StatusCode)
	}
}

func TestHTTPServerAbortsCommittedPanic(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	registry := metrics.New()
	mux := http.NewServeMux()
	mux.Handle("/panic", accesslog.HandlerOn("/panic", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10000")
		w.WriteHeader(202)
		_, _ = io.WriteString(w, "partial")
		_ = http.NewResponseController(w).Flush()
		panic("committed panic")
	}), nil, logger, nil))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(mux, nil, httpanswer.Options{Metrics: registry, Logger: logger})
	server.Start()
	defer server.Close()
	response, err := server.Client().Get(server.URL + "/panic")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err == nil || response.StatusCode != 202 || string(body) != "partial" || bytes.Contains(body, []byte("INTERNAL")) {
		t.Fatalf("committed answer = %d %q %v", response.StatusCode, body, err)
	}
	rows := accesslogtest.Lines(logged.String())
	if len(rows) != 1 || !strings.Contains(rows[0], "status=202") || !strings.Contains(rows[0], "aborted=true") {
		t.Fatalf("committed row = %v", rows)
	}
	requirePanicLine(t, logged.String())
	if !strings.Contains(string(registry.Text(httpanswer.HandlerPanicsMetric)), `answer="aborted"} 1`) {
		t.Fatalf("committed counter = %s", registry.Text(httpanswer.HandlerPanicsMetric))
	}
	assertHTTPAnswerHealth(t, server)
}

func TestHTTPServerClosesHijackedPanic(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	registry := metrics.New()
	mux := http.NewServeMux()
	mux.Handle("/socket", accesslog.HandlerOn("/socket", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
		_ = buffered.Flush()
		_ = conn
		panic("hijacked panic")
	}), nil, logger, nil))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(mux, nil, httpanswer.Options{Metrics: registry, Logger: logger})
	server.Start()
	defer server.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = fmt.Fprint(conn, "GET /socket HTTP/1.1\r\nHost: localhost\r\n\r\n")
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != 101 {
		t.Fatalf("upgrade = %v, %v", response, err)
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("hijacked panic did not close the socket: %v", err)
	}
	if !strings.Contains(string(registry.Text(httpanswer.HandlerPanicsMetric)), `answer="aborted"} 1`) {
		t.Fatalf("hijack counter = %s", registry.Text(httpanswer.HandlerPanicsMetric))
	}
	rows := accesslogtest.Lines(logged.String())
	if len(rows) != 1 || !strings.Contains(rows[0], "status=101") || !strings.Contains(rows[0], "aborted=true") {
		t.Fatalf("hijacked row = %v", rows)
	}
	assertHTTPAnswerHealth(t, server)
}

func TestHTTPServerPreservesAbortHandler(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	registry := metrics.New()
	mux := http.NewServeMux()
	mux.Handle("/abort", accesslog.HandlerOn("/abort", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }), nil, logger, nil))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(mux, nil, httpanswer.Options{Metrics: registry, Logger: logger})
	server.Start()
	defer server.Close()
	response, err := server.Client().Get(server.URL + "/abort")
	if response != nil {
		_ = response.Body.Close()
	}
	if err == nil {
		t.Fatal("ErrAbortHandler returned an HTTP answer")
	}
	if strings.Contains(logged.String(), "dispatch: a handler panicked") || strings.Contains(string(registry.Text(httpanswer.HandlerPanicsMetric)), "} 1") {
		t.Fatalf("ErrAbortHandler counted or logged: %s\n%s", logged.String(), registry.Text(httpanswer.HandlerPanicsMetric))
	}
	assertHTTPAnswerHealth(t, server)
}
