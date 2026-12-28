package bus

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func proxiedLookup(address string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		if key == SOCKS5ProxyEnvVar {
			return address, true
		}
		return "", false
	}
}

// If this test fails because it is brittle, delete it.
func TestAProxiedDialEndsAtTheConnectsDeadline(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the silent proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	closed := make(chan time.Time, 16)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 1<<10)
				for {
					if _, err := conn.Read(buf); err != nil {
						closed <- time.Now()
						return
					}
				}
			}()
		}
	}()
	dialer, err := socks5Proxy(proxiedLookup(listener.Addr().String()))
	if err != nil {
		t.Fatalf("read the proxy setting: %v", err)
	}

	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := connectWithContext(ctx, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", []string{"nats://nats.example.test:4222"}, nil, dialer, clock.Real(), connectCallbacks{}, nil)
	if err == nil {
		conn.Close()
		t.Fatal("a connect through a proxy that never answers succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), SOCKS5ProxyEnvVar+"="+dialer.Address()) {
		t.Fatalf("connect error %q, want the caller's deadline and the proxy's name", err)
	}
	if held := testwait.Receive(t, "the proxied dial to let the proxy's connection go", closed).Sub(started); held > 2500*time.Millisecond {
		t.Fatalf("the proxied dial held the proxy's connection %s, past the connect's one-second deadline", held)
	}
}

func TestConnectsSharingADialerRecordItsLastError(t *testing.T) {
	t.Parallel()
	dialer, err := socks5Proxy(proxiedLookup("127.0.0.1:1"))
	if err != nil {
		t.Fatalf("read the proxy setting: %v", err)
	}
	for _, name := range []string{"first dial", "second dial"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dialClock := clocktest.New(time.Now())
			conn, err := callOnDialClock(t, dialClock, "the dial through a refusing proxy", func() (*nats.Conn, error) {
				return connectWithContext(testwait.Context(t), newCallbackLines(slog.Default(), t.Name()), t.Name(), []string{"nats://nats.example.test:4222"}, nil, dialer, dialClock, connectCallbacks{}, nil)
			})
			if conn != nil {
				conn.Close()
			}
			if err == nil {
				t.Fatal("connect through a dead proxy succeeded")
			}
			for _, want := range []string{SOCKS5ProxyEnvVar, "127.0.0.1:1", "connection refused"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("connect error %q does not name %q", err, want)
				}
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("connect error %q reports the deadline, not the refusal", err)
			}
		})
	}
}
