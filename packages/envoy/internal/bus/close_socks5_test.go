package bus_test

import (
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
)

// A loopback proxy closes after one successful connect. The next connect makes ten failed
// dials, with retry waits driven by the fake dial clock. Its error must preserve both
// nats.ErrNoServers and the proxy dial's syscall.ECONNREFUSED, and name the proxy address.
// After Reopen, a connect succeeds and Accepted() rises. The first client is closed before
// the proxy so its reconnects cannot inflate that count.
func TestAProxyDialThatFindsNoServerPreservesTheNoServersIdentity(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testsocks5.Start(t, hostOf(t, uri))
	urls := []string{withHost(t, uri, unresolvable)}
	dialClock := clocktest.New(time.Now())
	options := bus.Answered(t, bus.WithName(t.Name()), bus.WithEnvironment(proxied(proxy.Addr)), bus.WithDialClock(dialClock))
	connect := func() (*bus.Client, error) {
		return bus.Connect(urls, options...)
	}
	client, err := bus.CallOnDialClock(t, dialClock, "connect through the proxy", connect)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	// Stop the first client so its reconnects cannot count as the later connect's acceptance.
	client.Close()
	proxy.Close()

	failed, err := bus.CallOnDialClock(t, dialClock, "connect through the closed proxy", connect)
	if failed != nil {
		failed.Close()
	}
	if !errors.Is(err, natsgo.ErrNoServers) {
		t.Fatalf("proxy dial finding no server answered %v, want errors.Is(nats.ErrNoServers)", err)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("proxy dial finding no server answered %v, want errors.Is(syscall.ECONNREFUSED): the proxy's own dial error", err)
	}
	if !strings.Contains(err.Error(), proxy.Addr) {
		t.Fatalf("proxy dial finding no server answered %v, want the proxy address %s", err, proxy.Addr)
	}

	accepted := proxy.Accepted()
	proxy.Reopen(t)
	reopened, err := bus.CallOnDialClock(t, dialClock, "connect through the reopened proxy", connect)
	if err != nil {
		t.Fatalf("connect through the reopened proxy: %v", err)
	}
	t.Cleanup(reopened.Close)
	if got := proxy.Accepted(); got <= accepted {
		t.Fatalf("the reopened proxy accepted %d connections, want more than %d", got, accepted)
	}
}
