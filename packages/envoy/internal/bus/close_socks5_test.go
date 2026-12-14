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
	"github.com/sjawhar/envoy/internal/testwait"
)

// A call whose wait for a connection dials one through the SOCKS5 proxy to replace the running
// client's closed connection, and finds no server through it, answers the loss of that connection
// (bus.ErrRequestLostWithConnection), as the same dial without a proxy does: nats.go's ErrNoServers
// stays in the dial's error beside the proxy's (connectTrying), and the client reads it as its closed
// connection's loss (ensureConnWithContext, lostIfClosed). The proxy refuses each CONNECT with
// RFC 1928's "connection refused" (Refuse), the one dial error nats.go reads as no server, and keeps
// its port while it does. The bus answers once its ten attempts have run out, about ten seconds on
// the wall clock. Once the proxy relays again (Relay), Reconnected matches the loss, the client is
// connected through a connection the proxy accepted since, and a call made then succeeds.
//
// The negative controls: connectTrying putting the proxy's dial error in ErrNoServers's place, and
// ensureConnWithContext answering its dial's error as it is, where the subscribe answers that dial
// error alone, which no caller retries: the row fails at its first check.
func TestADialThroughTheProxyThatFindsNoServerToReplaceAClosedConnectionIsLost(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testsocks5.Start(t, hostOf(t, uri))
	client, err := bus.Connect([]string{withHost(t, uri, unresolvable)}, bus.Answered(t, bus.WithEnvironment(proxied(proxy.Addr)))...)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	proxy.Refuse(0x05)
	client.Connection().Close()
	const subject = "envoy.closelost.socks5"
	_, err = client.SubscribeCore(subject, func(*natsgo.Msg) {})
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("a subscribe whose dial through the proxy found no server answered %v, want ErrRequestLostWithConnection", err)
	}
	if !strings.Contains(err.Error(), proxy.Addr) {
		t.Fatalf("the lost subscribe's error %q does not name the proxy %s", err, proxy.Addr)
	}
	accepted := proxy.Accepted()
	proxy.Relay()
	if !bus.Reconnected(testwait.Context(t), err) {
		t.Fatalf("Reconnected did not match %v once the proxy relayed again", err)
	}
	// nats.go's own status, which Reconnected waits for: client.Connected's flag follows it, set by
	// the replacement's install or the connection's callbacks.
	if !client.Connection().IsConnected() {
		t.Fatal("Reconnected answered true and the client is not connected")
	}
	if now := proxy.Accepted(); now <= accepted {
		t.Fatalf("the proxy accepted no connection between relaying again and Reconnected's answer (%d before, %d now), so the client did not reconnect through it", accepted, now)
	}
	if _, err := client.SubscribeCore(subject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("the subscribe made once the client reconnected through the proxy answered %v", err)
	}
}

func TestAProxyDialThatFindsNoServerPreservesTheNoServersIdentity(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testsocks5.StartClosed(t, hostOf(t, uri))
	urls := []string{withHost(t, uri, unresolvable)}
	dialClock := clocktest.New(time.Now())
	options := bus.Answered(t, bus.WithName(t.Name()), bus.WithEnvironment(proxied(proxy.Addr)), bus.WithDialClock(dialClock))
	connect := func() (*bus.Client, error) {
		return bus.Connect(urls, options...)
	}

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

	proxy.Open(t)
	opened, err := bus.CallOnDialClock(t, dialClock, "connect through the opened proxy", connect)
	if err != nil {
		t.Fatalf("connect through the opened proxy: %v", err)
	}
	t.Cleanup(opened.Close)
	if proxy.Accepted() == 0 {
		t.Fatalf("the opened proxy accepted no connection")
	}
}
