//go:build linux

package stream

import (
	"crypto/tls"
	"net"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	ctx := t.Context()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + transport.Path
	l, err := Listen(ctx, address, countBootTokens(new(atomic.Int32)), Options{RPCTimeout: time.Minute})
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
	accepted := testwait.Until(t, "the listener tracking the connection", func() (net.Conn, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for nc := range l.accepted {
			return nc, true
		}
		return nil, false
	})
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
