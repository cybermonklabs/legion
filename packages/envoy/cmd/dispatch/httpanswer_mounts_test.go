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
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type signedInAnswerIdentity struct{}

func (signedInAnswerIdentity) Login(*http.Request) (string, error) { return "alice@example.com", nil }

func checkMountStall(t *testing.T, handler http.Handler, path string, bound time.Duration, logged *logtest.Buffer, loggedRoute bool) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.Handle("/", handler)
	_, listener := startAnswerServer(t, mux, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: bound}})
	_, _, response, served := openAnswerConnection(t, listener, path, nil)
	if response.StatusCode != 200 {
		t.Fatalf("%s = %d", path, response.StatusCode)
	}
	observation := time.NewTimer(bound + time.Second)
	defer observation.Stop()
	{
		var pending answerWriteStart
		for {
			select {
			case pending = <-served.writes:
				if pending.size < 4096 {
					continue
				}
				select {
				case <-pending.finished:
					continue
				default:
				}
			case <-observation.C:
				t.Fatalf("%s never reached a socket-buffer-filling write", path)
			}
			break
		}
	}
	client := &http.Client{Timeout: time.Second}
	health, err := client.Get("http://" + listener.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("health while %s stalls: %v", path, err)
	}
	_ = health.Body.Close()
	client.CloseIdleConnections()
	if health.StatusCode != 200 {
		t.Fatalf("health while %s stalls = %d", path, health.StatusCode)
	}
	select {
	case <-served.closed:
	case <-observation.C:
		t.Fatalf("%s stayed open beyond its whole-answer bound", path)
	}
	if _, err := io.Copy(io.Discard, response.Body); err == nil {
		t.Fatalf("%s supplied its complete oversized answer", path)
	}
	var rows []string
	for _, row := range accesslogtest.Lines(logged.String()) {
		if strings.Contains(row, "path="+path+" ") {
			rows = append(rows, row)
		}
	}
	if !loggedRoute {
		if len(rows) != 0 {
			t.Fatalf("dashboard gained an access row: %v", rows)
		}
		return
	}
	if len(rows) != 1 || !strings.Contains(rows[0], "cut=write_deadline") || !strings.Contains(rows[0], "aborted=true") || !strings.Contains(rows[0], "status=200") || strings.Contains(rows[0], "status=499") || !strings.Contains(rows[0], "write_ms=") {
		t.Fatalf("%s final row = %v", path, rows)
	}
}

func TestHTTPAnswerCutsRegisteredRoutesAndDashboard(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
	database := storetest.Open(t)
	built, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	if err != nil {
		t.Fatal(err)
	}
	deps := built.APIDeps()
	deps.Identity = signedInAnswerIdentity{}
	deps.WhoamiOrigins = []string{strings.Repeat("x", 512<<10)}
	logged := &logtest.Buffer{}
	deps.Logger = slog.New(slog.NewTextHandler(logged, nil))
	deps.Store = nil
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	for _, path := range []string{"/api/v1/whoami", api.OpenAPIV2Path} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			checkMountStall(t, mux, path, bound, logged, true)
		})
	}
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, "large.bin"), bytes.Repeat([]byte("x"), 512<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "index.html"), []byte("<html><head></head><body>dashboard</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database, WebDistDir: dist})
	t.Run("/large.bin", func(t *testing.T) {
		t.Parallel()
		checkMountStall(t, router, "/large.bin", bound, logged, false)
	})
}

func fillSendQueue(t *testing.T, conn *net.TCPConn) {
	t.Helper()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 64<<10)
	for {
		if err := conn.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		called, written := false, 0
		var refused error
		err := raw.Write(func(fd uintptr) bool {
			called = true
			for {
				n, err := syscall.Write(int(fd), chunk)
				written += max(n, 0)
				switch {
				case errors.Is(err, syscall.EAGAIN):
					return false
				case err != nil && !errors.Is(err, syscall.EINTR):
					refused = err
					return true
				}
			}
		})
		if refused != nil {
			t.Fatalf("fill the connection's send queue: %v", refused)
		}
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("fill the connection's send queue: %v", err)
		}
		if called && written == 0 {
			break
		}
	}
	if err := conn.SetWriteDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
}

// TestHTTPAnswerBoundsSmallFinalFlush answers a small final response on a connection whose send
// queue the test filled while the handler waited: it wrote until a whole round of writes, of 50 ms,
// took no byte (fillSendQueue). So the answer's own write or flush is what blocks, and the
// connection closes within the answer's bound.
func TestHTTPAnswerBoundsSmallFinalFlush(t *testing.T) {
	t.Parallel()
	const bound = 150 * time.Millisecond
	for _, row := range []struct {
		name   string
		bounds httpanswer.Bounds
		answer func(*testing.T, http.ResponseWriter)
		cut    bool
	}{
		{"a whole answer", httpanswer.Bounds{Whole: bound}, func(_ *testing.T, w http.ResponseWriter) {
			_, _ = io.WriteString(w, "a small final response")
		}, true},
		{"a short download", httpanswer.Bounds{Whole: time.Minute, Download: bound}, func(_ *testing.T, w http.ResponseWriter) {
			httpanswer.Declare(w, httpanswer.Download)
			_, _ = io.WriteString(w, "a short download")
		}, true},
		{"a download that aborts after a successful write", httpanswer.Bounds{Whole: time.Minute, Download: bound}, func(t *testing.T, w http.ResponseWriter) {
			httpanswer.Declare(w, httpanswer.Download)
			if _, err := w.Write(bytes.Repeat([]byte("x"), 3<<10)); err != nil {
				t.Errorf("the download's write before its abort failed: %v", err)
			}
			panic(http.ErrAbortHandler)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			entered := make(chan struct{})
			release := make(chan struct{})
			logged := &logtest.Buffer{}
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-release
				row.answer(t, w)
			})
			loggedHandler := accesslog.HandlerOn("/small", handler, nil, slog.New(slog.NewTextHandler(logged, nil)), nil)
			_, listener := startAnswerServer(t, loggedHandler, httpanswer.Options{Bounds: row.bounds})
			client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			_ = client.SetReadBuffer(4096)
			served := <-listener.accepted
			_, _ = fmt.Fprint(client, "GET /small HTTP/1.1\r\nHost: localhost\r\n\r\n")
			<-entered
			fillSendQueue(t, served.TCPConn)
			close(release)
			awaitAnswerCut(t, served, bound)
			_ = client.SetReadDeadline(time.Now().Add(time.Second))
			_, _ = bufio.NewReader(client).ReadByte()
			requireAnswerRow(t, logged, http.StatusOK, row.cut)
		})
	}
}
