package bus

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// A proxied dial ends when the connect's deadline does, as a direct dial does (nats.go applies a
// connect's shortened timeout only to its own dialer, so connectTrying cuts the proxy dialer's own
// bound to what is left of the deadline: socks5Dialer.bounded). A proxy that accepts the connection
// and never answers the SOCKS5 greeting holds the dial open until the client closes it. The row
// sets a connect timeout past any test binary's deadline (WithConnectTimeout), so only the
// connect's shorter deadline can make the client let the proxy's connection go, and it waits for
// that release (testwait): a proxied dial not cut to the deadline leaves the proxy connected and
// the wait gives up.
func TestAProxiedDialEndsAtTheConnectsDeadline(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the silent proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	closed := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		stop := context.AfterFunc(t.Context(), func() { _ = conn.Close() })
		defer stop()
		// Read until the client closes its end: the proxy answers nothing.
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}()
	opts := parseConnectOptions([]DialOption{WithConnectTimeout(24 * time.Hour)})
	dialer, err := socks5Proxy(proxiedLookup(listener.Addr().String()), opts.connectTimeout)
	if err != nil {
		t.Fatalf("read the proxy setting: %v", err)
	}

	// The connect's deadline is the input under test, not a wait for the proxy.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	conn, err := connectWithContext(ctx, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", []string{"nats://nats.example.test:4222"}, opts.connectionSettings(nil), dialer, clock.Real(), connectCallbacks{}, nil)
	if err == nil {
		conn.Close()
		t.Fatal("a connect through a proxy that never answers succeeded")
	}
	testwait.Receive(t, "the proxied dial to let the proxy's connection go", closed)
}

// Two connects through one dialer record and read errors from the same record, as
// a client's background recovery and a publish's replacement dial do. Wait for
// both retry timers before advancing the fake clock so the connects make each
// attempt together, exercising concurrent access to the record under -race.
func TestConnectsSharingADialerRecordItsLastError(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	opts := parseConnectOptions([]DialOption{WithConnectTimeout(UntilGiveUp(t))})
	dialer, err := socks5Proxy(proxiedLookup(refused), opts.connectTimeout)
	if err != nil {
		t.Fatalf("read the proxy setting: %v", err)
	}
	settings := opts.connectionSettings(nil)
	fake := clocktest.New(time.Unix(0, 0))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := connectTrying(t.Context(), connectTries, connectRetryWait, fake, newCallbackLines(slog.Default(), "shared-dialer-test"), "shared-dialer-test", []string{"nats://nats.example.test:4222"}, settings, dialer, connectCallbacks{}, nil)
			if conn != nil {
				conn.Close()
			}
			errs[i] = err
		}()
	}
	for range connectTries {
		fake.AwaitArmedCountAt(t, "both shared-dialer retry waits", fake.Now().Add(connectRetryWait), len(errs))
		fake.Advance(connectRetryWait)
	}
	testwait.Returns(t, "both connects through the shared dialer to return", wg.Wait)
	for i, err := range errs {
		if err == nil {
			t.Fatalf("connect %d through a dead proxy succeeded", i)
		}
		for _, want := range []string{SOCKS5ProxyEnvVar, refused, "connection refused"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("connect %d error %q does not name %q", i, err, want)
			}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("connect %d error %q is a deadline's, with no deadline set", i, err)
		}
	}
}
