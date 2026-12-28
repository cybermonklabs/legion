//go:build linux

package stream

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

func TestAnAcceptedConnectionHasKeepaliveAndUserTimeout(t *testing.T) {
	h := startListener(t, harnessOptions{})
	h.connect(testToken)
	accepted, ok := h.conn().nc.(*net.TCPConn)
	if !ok {
		t.Fatalf("accepted connection = %T, want *net.TCPConn", h.conn().nc)
	}
	requireKeepaliveAndUserTimeout(t, accepted)
}

func TestAConnectionAcceptedOverTLSHasKeepaliveAndUserTimeout(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + transport.Path
	l, err := Listen(ctx, address, countBootTokens(new(atomic.Int32)), Options{RPCTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = l
	server.StartTLS()
	dial, err := transport.NewDial("wss", writeWorkerTestCA(t, server.Certificate().Raw))
	if err != nil {
		t.Fatal(err)
	}
	client, err := dial(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var accepted net.Conn
	for accepted == nil {
		if ctx.Err() != nil {
			t.Fatal("the listener tracked no connection")
		}
		l.mu.Lock()
		for nc := range l.accepted {
			accepted = nc
		}
		l.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	overTLS, ok := accepted.(interface{ NetConn() net.Conn }).NetConn().(*tls.Conn)
	if !ok {
		t.Fatalf("connection under the WebSocket of %T is not TLS", accepted)
	}
	requireKeepaliveAndUserTimeout(t, overTLS.NetConn().(*net.TCPConn))
}

func requireKeepaliveAndUserTimeout(t *testing.T, accepted *net.TCPConn) {
	t.Helper()
	raw, err := accepted.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []struct {
		name             string
		level, opt, want int
	}{
		{"SO_KEEPALIVE", unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1},
		{"TCP_KEEPIDLE", unix.IPPROTO_TCP, unix.TCP_KEEPIDLE, 15},
		{"TCP_KEEPINTVL", unix.IPPROTO_TCP, unix.TCP_KEEPINTVL, 15},
		{"TCP_KEEPCNT", unix.IPPROTO_TCP, unix.TCP_KEEPCNT, 9},
		{"TCP_USER_TIMEOUT", unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, 120_000},
	} {
		var got int
		var readErr error
		if err := raw.Control(func(fd uintptr) {
			got, readErr = unix.GetsockoptInt(int(fd), option.level, option.opt)
		}); err != nil {
			t.Fatal(err)
		}
		if readErr != nil {
			t.Fatal(readErr)
		}
		if got != option.want {
			t.Errorf("%s = %d, want %d", option.name, got, option.want)
		}
	}
}
