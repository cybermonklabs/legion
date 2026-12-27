package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const listingAnswerWhole = 500 * time.Millisecond

// listingAnswerServer serves handler through the answer boundary with a short whole-answer bound
// and a 4 KiB socket write buffer, so a reader that stops reading blocks the listing's writes.
// It answers when each connection closed.
func listingAnswerServer(t *testing.T, handler http.Handler) (*httptest.Server, <-chan time.Time) {
	t.Helper()
	closed := make(chan time.Time, 8)
	server := httptest.NewUnstartedServer(httpanswer.Wrap(handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: listingAnswerWhole}}))
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetWriteBuffer(4096)
		}
		return ctx
	}
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- time.Now()
		}
	}
	server.Start()
	testcleanup.Add(t, server.Close)
	return server, closed
}

func lastListingLine(t *testing.T, logged *logBuffer, count int) string {
	t.Helper()
	var lines []string
	testwait.Eventually(t, fmt.Sprintf("access-log line %d of the listings", count), func() bool {
		lines = accesslogtest.Lines(logged.String())
		return len(lines) >= count
	})
	return lines[count-1]
}

// TestAStreamedListingKeepsItsOwnEndPastTheWholeAnswerBound proves that the unpaged listing is
// an answer of its own kind under the server's answer boundary: its writes end at its own bound,
// counted from its start (Deps.IssueStreamBound, which DISPATCH_ISSUE_STREAM_BOUND sets, 130 s
// unset), and not at the whole-answer bound. A reader that keeps reading gets the whole listing
// long after the whole-answer bound has passed, and a reader that stops reading is cut no earlier
// than the listing's bound and within a second after it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAStreamedListingKeepsItsOwnEndPastTheWholeAnswerBound(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const issues = 300
	seedSmallStreamIssues(t, database, "OWN", issues)
	setIssueStreamBlockSize(served, 20)
	logged := captureLog(t)
	const path = "/api/v1/issues?project=OWN"

	t.Run("a slow reader finishes past the whole-answer bound", func(t *testing.T) {
		setIssueStreamBound(served, 10*time.Second)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
			if fetch >= 2 {
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)
		server, _ := listingAnswerServer(t, handler)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Dispatch-User", "alice")
		began := time.Now()
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("request the listing: %v", err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		took := time.Since(began)
		var parsed []displaymodel.IssueSummary
		if response.StatusCode != http.StatusOK || readErr != nil || json.Unmarshal(body, &parsed) != nil || len(parsed) != issues {
			t.Fatalf("a slow reader's listing answered %d with %d bytes (%v) after %s, want all %d issues: the listing was cut, as a whole answer is at its %s bound",
				response.StatusCode, len(body), readErr, took, issues, listingAnswerWhole)
		}
		if took < 2*listingAnswerWhole {
			t.Fatalf("the paced listing took %s, under twice the %s whole-answer bound, so it does not show the bound left it alone", took, listingAnswerWhole)
		}
		line := lastListingLine(t, logged, 1)
		if aborted, _ := horizontest.Field(line, "aborted"); aborted == "true" {
			t.Fatalf("the finished listing's line is aborted: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("a stalled reader is cut at the listing's bound", func(t *testing.T) {
		const bound = 2 * time.Second
		setIssueStreamBound(served, bound)
		server, closed := listingAnswerServer(t, handler)
		conn, err := net.DialTCP("tcp", nil, server.Listener.Addr().(*net.TCPAddr))
		if err != nil {
			t.Fatalf("dial the server: %v", err)
		}
		defer func() { _ = conn.Close() }()
		if err := conn.SetReadBuffer(4096); err != nil {
			t.Fatal(err)
		}
		sent := time.Now()
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nX-Dispatch-User: alice\r\n\r\n", path, server.Listener.Addr()); err != nil {
			t.Fatalf("send the request: %v", err)
		}
		reader := bufio.NewReaderSize(conn, 256)
		if status, err := reader.ReadString('\n'); err != nil || !strings.Contains(status, "200") {
			t.Fatalf("status line = %q (%v), want 200", status, err)
		}
		for {
			header, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read a header: %v", err)
			}
			if header == "\r\n" {
				break
			}
		}
		if _, err := reader.ReadByte(); err != nil {
			t.Fatalf("read the first body byte: %v", err)
		}
		cut := testwait.Receive(t, "the stalled listing's connection to close", closed).Sub(sent)
		if cut < bound {
			t.Fatalf("the stalled listing was cut %s after its request, before its own %s bound", cut, bound)
		}
		if cut > bound+time.Second {
			t.Fatalf("the stalled listing was cut %s after its request, more than a second past its %s bound", cut, bound)
		}
		line := lastListingLine(t, logged, 2)
		if aborted, _ := horizontest.Field(line, "aborted"); aborted != "true" {
			t.Errorf("the cut listing's line is not aborted: %s", line)
		}
		if status, _ := horizontest.Field(line, "status"); status == "499" {
			t.Errorf("the cut listing logged status=499 (client close), want the server's cut: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})
}
