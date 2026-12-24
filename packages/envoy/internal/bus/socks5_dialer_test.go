package bus

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func proxiedLookup(address string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		if key == SOCKS5ProxyEnvVar {
			return address, true
		}
		return "", false
	}
}

// firstCallDeadline starts its deadline when connectTrying first reads the context, not while
// a loaded runner is still preparing the dial.
type firstCallDeadline struct {
	context.Context
	within   time.Duration
	once     sync.Once
	deadline time.Time
	done     chan struct{}
	timer    *time.Timer
}

func newFirstCallDeadline(parent context.Context, within time.Duration) *firstCallDeadline {
	return &firstCallDeadline{Context: parent, within: within, done: make(chan struct{})}
}

func (c *firstCallDeadline) fix() {
	c.once.Do(func() {
		c.deadline = time.Now().Add(c.within)
		c.timer = time.AfterFunc(c.within, func() { close(c.done) })
	})
}

func (c *firstCallDeadline) Deadline() (time.Time, bool) {
	c.fix()
	return c.deadline, true
}

func (c *firstCallDeadline) Done() <-chan struct{} {
	c.fix()
	return c.done
}

func (c *firstCallDeadline) Err() error {
	c.fix()
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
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
	closed := make(chan struct{}, 16)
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
						closed <- struct{}{}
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
	dialer.timeout = testwait.UntilGiveUp(t) + time.Hour

	ctx := newFirstCallDeadline(context.Background(), time.Second)
	conn, err := connectWithContext(ctx, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", []string{"nats://nats.example.test:4222"}, nil, dialer, clock.Real(), connectCallbacks{}, nil)
	if err == nil {
		conn.Close()
		t.Fatal("a connect through a proxy that never answers succeeded")
	}
	testwait.Receive(t, "the proxied dial, cut at the connect's deadline, to let the proxy's connection go", closed)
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
