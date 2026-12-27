package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/logtest"
)

type answerWriteStart struct {
	size     int
	finished <-chan struct{}
}

type answerTestConn struct {
	*net.TCPConn
	writes  chan answerWriteStart
	written atomic.Int64
	closed  chan struct{}
}

func (c *answerTestConn) Write(body []byte) (int, error) {
	finished := make(chan struct{})
	select {
	case c.writes <- answerWriteStart{size: len(body), finished: finished}:
	default:
	}
	n, err := c.TCPConn.Write(body)
	c.written.Add(int64(n))
	close(finished)
	return n, err
}

func (c *answerTestConn) ReadFrom(source io.Reader) (int64, error) {
	finished := make(chan struct{})
	size := 0
	if limited, ok := source.(*io.LimitedReader); ok {
		size = int(limited.N)
	}
	select {
	case c.writes <- answerWriteStart{size: size, finished: finished}:
	default:
	}
	n, err := c.TCPConn.ReadFrom(source)
	c.written.Add(n)
	close(finished)
	return n, err
}

type answerTestListener struct {
	*net.TCPListener
	accepted chan *answerTestConn
}

func (l *answerTestListener) Accept() (net.Conn, error) {
	conn, err := l.AcceptTCP()
	if err != nil {
		return nil, err
	}
	if err := conn.SetWriteBuffer(4096); err != nil {
		_ = conn.Close()
		return nil, err
	}
	wrapped := &answerTestConn{TCPConn: conn, writes: make(chan answerWriteStart, 64), closed: make(chan struct{})}
	l.accepted <- wrapped
	return wrapped, nil
}

func TestWholeAnswerCutsBlockedReader(t *testing.T) {
	t.Parallel()
	const wholeBound = 250 * time.Millisecond
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	body := bytes.Repeat([]byte("x"), 8<<20)
	blocked := accesslog.HandlerOn("/api/v1/blocked", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(http.StatusAccepted)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		_, _ = w.Write(body)
	}), nil, logger, nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		blocked.ServeHTTP(w, r)
	})
	raw, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	listener := &answerTestListener{TCPListener: raw, accepted: make(chan *answerTestConn, 8)}
	server := newHTTPServer(handler, time.Now, nil, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: wholeBound}})
	server.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			close(conn.(*answerTestConn).closed)
		}
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-serveDone; err != http.ErrServerClosed {
			t.Errorf("Serve: %v", err)
		}
	})
	client, err := net.DialTCP("tcp", nil, raw.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if err := client.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	accepted := <-listener.accepted
	closed := accepted.closed
	if _, err := fmt.Fprint(client, "GET /api/v1/blocked HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.StatusCode)
	}
	headerAt := time.Now()
	observation := time.NewTimer(wholeBound + time.Second)
	defer observation.Stop()
	var pending answerWriteStart
	for pending.size <= 8192 {
		select {
		case pending = <-accepted.writes:
		case <-observation.C:
			t.Fatal("handler never filled the bounded socket buffers")
		}
	}
	select {
	case <-pending.finished:
		t.Fatal("oversized socket write completed without a reading client")
	default:
	}
	if accepted.written.Load() == 0 {
		t.Fatal("no response header reached the socket before its body blocked")
	}
	health := &http.Client{Timeout: time.Second}
	healthResponse, err := health.Get("http://" + raw.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("another connection could not get health: %v", err)
	}
	_ = healthResponse.Body.Close()
	health.CloseIdleConnections()
	if healthResponse.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", healthResponse.StatusCode)
	}
	select {
	case <-closed:
	case <-observation.C:
		t.Fatalf("whole answer connection remains open %s after its header; socket write of %d bytes blocked with send/receive buffers set to 4096", time.Since(headerAt), pending.size)
	}
	for _, field := range []string{"status=202", "cut=write_deadline", "aborted=true", "write_ms="} {
		if !strings.Contains(logged.String(), field) {
			t.Errorf("access log lacks %q: %s", field, logged.String())
		}
	}
	if strings.Contains(logged.String(), "status=499") {
		t.Errorf("server deadline was logged as a client close: %s", logged.String())
	}
	if _, err := io.Copy(io.Discard, response.Body); err == nil {
		t.Error("cut response unexpectedly supplied its complete body")
	}
}
