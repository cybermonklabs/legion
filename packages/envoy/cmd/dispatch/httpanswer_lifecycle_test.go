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

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startAnswerServer(t *testing.T, handler http.Handler, options httpanswer.Options) (*http.Server, *answerTestListener) {
	t.Helper()
	raw, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	listener := &answerTestListener{TCPListener: raw, accepted: make(chan *answerTestConn, 16)}
	server := newHTTPServer(handler, time.Now, nil, options)
	server.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			close(conn.(*answerTestConn).closed)
		}
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	})
	return server, listener
}

func openAnswerConnection(t *testing.T, listener *answerTestListener, path string, header http.Header) (*net.TCPConn, *bufio.Reader, *http.Response, *answerTestConn) {
	t.Helper()
	client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	accepted := <-listener.accepted
	if _, err := fmt.Fprintf(client, "GET %s HTTP/1.1\r\nHost: localhost\r\n", path); err != nil {
		t.Fatal(err)
	}
	if err := header.Write(client); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(client, "\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(client)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, reader, response, accepted
}

func awaitAnswerCut(t *testing.T, served *answerTestConn, bound time.Duration) {
	t.Helper()
	expired := time.NewTimer(bound + time.Second)
	defer expired.Stop()
	select {
	case <-served.closed:
	case <-expired.C:
		t.Fatal("blocked answer's connection did not close within its bound plus one second")
	}
}

func waitAnswerRows(t *testing.T, logged *logtest.Buffer) []string {
	t.Helper()
	return testwait.Until(t, "the completed HTTP answer's access row", func() ([]string, bool) {
		rows := accesslogtest.Lines(logged.String())
		return rows, len(rows) != 0
	})
}

func requireAnswerRow(t *testing.T, logged *logtest.Buffer, status int, cut bool) {
	t.Helper()
	rows := waitAnswerRows(t, logged)
	if len(rows) != 1 {
		t.Fatalf("access rows = %v, want one", rows)
	}
	if !strings.Contains(rows[0], fmt.Sprintf("status=%d", status)) || strings.Contains(rows[0], "status=499") {
		t.Fatalf("sent status missing from %s", rows[0])
	}
	if cut && (!strings.Contains(rows[0], "cut=write_deadline") || !strings.Contains(rows[0], "aborted=true")) {
		t.Fatalf("deadline outcome missing from %s", rows[0])
	}
}

func TestHTTPAnswerFinalBufferAndConnectionReuse(t *testing.T) {
	t.Parallel()
	const whole = 200 * time.Millisecond
	committed := make(chan struct{})
	release := make(chan struct{})
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	mux := http.NewServeMux()
	mux.Handle("/first", accesslog.HandlerOn("/first", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
		close(committed)
		<-release
		_, _ = io.WriteString(w, "small final buffered response")
	}), nil, logger, nil))
	mux.HandleFunc("/next", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "next") })
	_, listener := startAnswerServer(t, mux, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole}})
	client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprint(client, "GET /first HTTP/1.1\r\nHost: localhost\r\n\r\n")
	<-committed
	almost := time.NewTimer(3 * whole / 4)
	defer almost.Stop()
	<-almost.C
	close(release)
	reader := bufio.NewReader(client)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != 200 || string(body) != "small final buffered response" {
		t.Fatalf("final-buffered response = %d %q %v", response.StatusCode, body, err)
	}
	oldDeadline := time.NewTimer(whole / 2)
	defer oldDeadline.Stop()
	<-oldDeadline.C
	_, _ = fmt.Fprint(client, "GET /next HTTP/1.1\r\nHost: localhost\r\n\r\n")
	response, err = http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("second request inherited the old deadline: %v", err)
	}
	body, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != 200 || string(body) != "next" {
		t.Fatalf("same-connection next response = %d %q %v", response.StatusCode, body, err)
	}
	if !strings.Contains(logged.String(), "write_ms=") {
		t.Fatalf("whole answer has no write_ms: %s", logged.String())
	}
	requireAnswerRow(t, logged, 200, false)
}

func TestHTTPAnswerVoidFlushCutIsLogged(t *testing.T) {
	t.Parallel()
	const bound = 150 * time.Millisecond
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler := accesslog.HandlerOn("/flush", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(202)
		flusher := w.(http.Flusher)
		for range 1 << 20 {
			if _, err := w.Write(bytes.Repeat([]byte("x"), 1024)); err != nil {
				return
			}
			flusher.Flush()
		}
	}), nil, logger, nil)
	_, listener := startAnswerServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: bound}})
	_, _, _, served := openAnswerConnection(t, listener, "/flush", nil)
	awaitAnswerCut(t, served, bound)
	requireAnswerRow(t, logged, 202, true)
}

func TestHTTPAnswerLeavesUnloggedMountUnlogged(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	server := httptest.NewUnstartedServer(nil)
	server.Config = newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "unlogged") }), time.Now, nil, httpanswer.Options{Logger: slog.New(slog.NewTextHandler(logged, nil))})
	server.Start()
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if len(accesslogtest.Lines(logged.String())) != 0 {
		t.Fatalf("boundary added an access row: %s", logged.String())
	}
}
