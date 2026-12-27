package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestHTTPAnswerRealArtifactVersionUsesSelectedBudget(t *testing.T) {
	t.Parallel()
	const whole = 120 * time.Millisecond
	const download = 250 * time.Millisecond
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	handler, database, _ := newTestServer(t, testServerOptions{logger: logger})
	issue := fileIssue(t, handler)
	markdown := "# Transport\n\n" + strings.Repeat("a bounded answer has many ordinary words. ", 20000)
	document := createIssueDocument(t, handler, issue, "large.md", markdown)
	awaitSettledDocuments(t, database)
	fileBytes := pngBytes(strings.Repeat("x", 8<<20))
	upload := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "large.png"}, "large.png", "image/png", fileBytes, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", upload.Code, upload.Body.String())
	}
	file := decodeBody[uploaded](t, upload).Artifact
	for _, row := range []struct {
		path    string
		healthy bool
	}{
		{"/api/v2/artifacts/" + document.ID + "/versions/1", false},
		{"/api/v2/artifacts/" + file.ID + "/versions/1", true},
		{"/api/v2/artifacts/" + document.ID + "/versions/1?download=true", true},
	} {
		logStart := len(logged.String())
		closed := make(chan struct{})
		server := httptest.NewUnstartedServer(httpanswer.Wrap(handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole, Download: download}, Logger: logger}))
		server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetWriteBuffer(4096)
			}
			return ctx
		}
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				close(closed)
			}
		}
		server.Start()
		conn, err := net.DialTCP("tcp", nil, server.Listener.Addr().(*net.TCPAddr))
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadBuffer(64 << 10); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nX-Dispatch-User: alice\r\n\r\n", row.path)
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("%s = %v %v", row.path, response, err)
		}
		if row.healthy {
			until := time.Now().Add(3 * whole)
			pace := time.NewTicker(5 * time.Millisecond)
			buffer := make([]byte, 8<<10)
			for time.Now().Before(until) {
				if _, err := io.ReadFull(response.Body, buffer); err != nil {
					t.Fatalf("healthy selected file %s cut before three whole bounds: %v; remaining=%s; access log:\n%s", row.path, err, time.Until(until), logged.String()[logStart:])
				}
				<-pace.C
			}
			pace.Stop()
		}
		expired := time.NewTimer(download + time.Second)
		select {
		case <-closed:
		case <-expired.C:
			t.Fatalf("%s did not cut the blocked reader", row.path)
		}
		expired.Stop()
		_ = conn.Close()
		server.Close()
		found := false
		for _, line := range strings.Split(logged.String()[logStart:], "\n") {
			path, _, _ := strings.Cut(row.path, "?")
			if strings.Contains(line, "path="+path+" ") && strings.Contains(line, "cut=write_deadline") {
				found = true
				if strings.Contains(line, "write_ms=") == row.healthy {
					t.Fatalf("selected budget disagrees with real transport: %s", line)
				}
			}
		}
		if !found {
			t.Fatalf("%s has no deadline cut row: %s", row.path, logged.String())
		}
	}
}
