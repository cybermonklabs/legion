package bus

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// proxiedLookup is a connect's environment that names the proxy at address.
func proxiedLookup(address string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		if key == SOCKS5ProxyEnvVar {
			return address, true
		}
		return "", false
	}
}

// firstCallDeadline is a context whose deadline is fixed at the first call of any of its methods
// (Deadline, Done or Err), within after that call, and is the same for every call from then on:
// Done is closed and Err answers context.DeadlineExceeded once that deadline passes, and Value is
// the parent's. A connect reads its context before it dials (connectTrying reads Err, then
// Deadline), so the deadline it cuts into its dial cannot pass before the dial starts, however
// slowly a loaded runner gets there.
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

// A proxied dial ends when the connect's deadline does, as a direct dial does (nats.go applies a
// connect's shortened timeout only to its own dialer). A proxy that accepts the connection and
// never answers the SOCKS5 greeting holds the dial open. The dialer's own timeout, the bus's
// five-second connect timeout, is set past the test binary's deadline, so only the connect's
// one-second deadline, which the connect cuts into the proxied dial (socks5Dialer.bounded), can let
// the proxy's connection go before the test's give-up. That deadline is fixed when the connect
// first reads its context (firstCallDeadline).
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
				// Read until the client closes its end: the proxy answers nothing.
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

// Two connects through one dialer at once record their dial errors in the one record and read it
// back, as a client's background recovery and a publish's replacement dial do: each dial stores on
// the goroutine nats.go dials from while the other connect loads at the end of its attempts. Run
// under -race, as //packages/envoy/internal/bus:bus_test runs it, a record that is not synchronized
// fails here. Each connect makes the bus's ten attempts a second apart, so this takes about ten
// seconds.
func TestConnectsSharingADialerRecordItsLastError(t *testing.T) {
	t.Parallel()
	dialer, err := socks5Proxy(proxiedLookup("127.0.0.1:1"))
	if err != nil {
		t.Fatalf("read the proxy setting: %v", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i) * 500 * time.Millisecond)
			conn, err := connectWithContext(context.Background(), newCallbackLines(slog.Default(), "shared-dialer-test"), "shared-dialer-test", []string{"nats://nats.example.test:4222"}, nil, dialer, clock.Real(), connectCallbacks{}, nil)
			if conn != nil {
				conn.Close()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err == nil {
			t.Fatalf("connect %d through a dead proxy succeeded", i)
		}
		for _, want := range []string{SOCKS5ProxyEnvVar, "127.0.0.1:1", "connection refused"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("connect %d error %q does not name %q", i, err, want)
			}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("connect %d error %q is a deadline's, with no deadline set", i, err)
		}
	}
}
