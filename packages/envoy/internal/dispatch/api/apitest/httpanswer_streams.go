//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func AnswerSocketServer(t *testing.T, handler http.Handler, options httpanswer.Options) (*httptest.Server, <-chan time.Time) {
	t.Helper()
	server := httptest.NewUnstartedServer(httpanswer.Wrap(handler, options))
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetWriteBuffer(4096)
		}
		return ctx
	}
	closed := make(chan time.Time, 8)
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- time.Now():
			default:
			}
		}
	}
	server.Start()
	testcleanup.Add(t, server.Close)
	return server, closed
}

func SendAnswerRequest(t *testing.T, server *httptest.Server, path string, accepts ...string) *net.TCPConn {
	t.Helper()
	conn, err := net.DialTCP("tcp", nil, server.Listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	if err := conn.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var accept string
	for _, mediaType := range accepts {
		accept += "Accept: " + mediaType + "\r\n"
	}
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nX-Dispatch-User: alice\r\n%s\r\n", path, accept); err != nil {
		t.Fatal(err)
	}
	return conn
}
