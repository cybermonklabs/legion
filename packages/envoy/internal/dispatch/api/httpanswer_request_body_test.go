package api

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestHTTPAnswerClosesARouteReadPastItsLimitWhoseLastByteIsHeldBack sends a table route a body
// one byte past its limit and holds back one byte more, with no Connection: close. The route reads
// past its limit, so the drain before its answer arms no bound of its own, and the answer
// boundary's read deadline ends net/http's wait for that last byte at the answer's own deadline:
// the connection closes within the whole-answer bound and a second, after a 413 or with none.
func TestHTTPAnswerClosesARouteReadPastItsLimitWhoseLastByteIsHeldBack(t *testing.T) {
	t.Parallel()
	const whole = 300 * time.Millisecond
	handler, _, _ := newTestServer(t, testServerOptions{})
	server, closed := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole}})
	conn, err := net.DialTCP("tcp", nil, server.Listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	const opening = `{"title":"`
	body := opening + strings.Repeat("x", int(maxJSONRequestBytes)+1-len(opening))
	if _, err := fmt.Fprintf(conn, "POST /api/v1/issues HTTP/1.1\r\nHost: localhost\r\nX-Dispatch-User: alice\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body)+1, body); err != nil {
		t.Fatal(err)
	}
	sent := time.Now()
	within := sent.Add(whole + time.Second)
	if err := conn.SetReadDeadline(within); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		t.Fatalf("POST /api/v1/issues with a body of %d bytes, past its %d-byte limit, its last byte held back, left its connection open %s after it: %v", len(body)+1, maxJSONRequestBytes, time.Since(sent), err)
	case err == nil:
		_ = response.Body.Close()
		if response.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("the body past its limit was answered %d, want 413 or the connection closed", response.StatusCode)
		}
	case !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, syscall.ECONNRESET):
		t.Fatalf("the connection of the body past its limit ended with %v, want a 413 or its close", err)
	}
	expired := time.NewTimer(time.Until(within))
	defer expired.Stop()
	select {
	case <-closed:
	case <-expired.C:
		t.Fatalf("the server holds the connection whose body's last byte is held back %s after the request", time.Since(sent))
	}
}
