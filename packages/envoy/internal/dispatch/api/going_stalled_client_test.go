package api

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type stalledCommandWriter struct {
	http.ResponseWriter
	started chan struct{}
	once    sync.Once
	err     error
}

func (out *stalledCommandWriter) Unwrap() http.ResponseWriter { return out.ResponseWriter }
func (out *stalledCommandWriter) WriteHeader(status int) {
	out.Header().Del("Content-Length")
	out.ResponseWriter.WriteHeader(status)
}
func (out *stalledCommandWriter) Write(data []byte) (int, error) {
	out.once.Do(func() {
		close(out.started)
		_, out.err = out.ResponseWriter.Write(make([]byte, 8<<20))
	})
	if out.err != nil {
		return 0, out.err
	}
	return out.ResponseWriter.Write(data)
}
func TestCommandStalledClient(t *testing.T) {
	for _, suffix := range []string{"status", "events"} {
		t.Run(suffix, func(t *testing.T) {
			w := newCommandWitness(t)
			source := createTestIssue(t, w.bob, "CHART", "stalled response")
			id := startCommandBarRun(t, w.alice, "")
			path := commandBarRuns + "/" + id
			requireCommandStatus(t, "stop", dispatchRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
			if err := recordGoingSources(t.Context(), w.db.Pool, id, "dispatch_read", []string{"/api/v2/issues/" + source}, nil); err != nil {
				t.Fatal(err)
			}
			if suffix == "events" {
				path += "/events"
			}
			started := make(chan struct{})
			done := make(chan error, 1)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				stalled := &stalledCommandWriter{ResponseWriter: out, started: started}
				defer func() { done <- stalled.err }()
				w.alice.ServeHTTP(stalled, r)
			}))
			srv.Config.ConnState = func(conn net.Conn, s http.ConnState) {
				if s == http.StateNew {
					if err := conn.(*net.TCPConn).SetWriteBuffer(4096); err != nil {
						t.Error(err)
					}
				}
			}
			srv.Start()
			defer srv.Close()
			conn, err := net.DialTimeout("tcp", strings.TrimPrefix(srv.URL, "http://"), 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.(*net.TCPConn).SetReadBuffer(4096); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: example.com\r\n\r\n", path); err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no protected send")
			}
			if commandWriterCanEnter(t, w.db, "CHART") {
				t.Fatal("project unlocked before protected send")
			}
			select {
			case err := <-done:
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("expected socket timeout before disconnect, got %v", err)
				}
				if !commandWriterCanEnter(t, w.db, "CHART") {
					t.Fatal("writer still excluded after timeout")
				}
				t.Logf("%s timed out with unread socket open, project writer released: %v", suffix, err)
			case <-time.After(9 * time.Second):
				t.Fatalf("stalled %s retained the project lock: %t", suffix, !commandWriterCanEnter(t, w.db, "CHART"))
			}
		})
	}
}
