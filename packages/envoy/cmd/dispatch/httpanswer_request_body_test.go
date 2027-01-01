package main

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// TestHTTPAnswerClosesACSPReportPastItsCapWhoseLastByteIsHeldBack sends POST /api/csp-reports
// a body one byte past its 64 KiB cap and holds back one byte more, with no Connection: close. The
// route reads past its cap through http.MaxBytesReader and answers 413 without reading the rest,
// and the answer boundary's read deadline ends net/http's wait for that last byte at the answer's
// own deadline: the connection closes within the whole-answer bound and a second, after a 413 or
// with none.
func TestHTTPAnswerClosesACSPReportPastItsCapWhoseLastByteIsHeldBack(t *testing.T) {
	t.Parallel()
	const whole = 300 * time.Millisecond
	const reportCap = 64 << 10
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: storetest.Open(t)})
	_, listener := startAnswerServer(t, router, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole}})
	client, err := net.DialTCP("tcp", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	served := <-listener.accepted
	body := strings.Repeat("x", reportCap+1)
	if _, err := fmt.Fprintf(client, "POST /api/csp-reports HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/csp-report\r\nContent-Length: %d\r\n\r\n%s", len(body)+1, body); err != nil {
		t.Fatal(err)
	}
	sent := time.Now()
	within := sent.Add(whole + time.Second)
	if err := client.SetReadDeadline(within); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(client), nil)
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		t.Fatalf("a CSP report of %d bytes, past its %d-byte cap, its last byte held back, left its connection open %s after it: %v", len(body)+1, reportCap, time.Since(sent), err)
	case err == nil:
		_ = response.Body.Close()
		if response.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("the CSP report past its cap was answered %d, want 413 or the connection closed", response.StatusCode)
		}
	case !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, syscall.ECONNRESET):
		t.Fatalf("the connection of the CSP report past its cap ended with %v, want a 413 or its close", err)
	}
	expired := time.NewTimer(time.Until(within))
	defer expired.Stop()
	select {
	case <-served.closed:
	case <-expired.C:
		t.Fatalf("the server holds the connection whose CSP report's last byte is held back %s after the request", time.Since(sent))
	}
}
