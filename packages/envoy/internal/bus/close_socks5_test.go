package bus_test

import (
	"errors"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A call whose wait for a connection dials one through the SOCKS5 proxy to replace the running
// client's closed connection, and finds the proxy refusing every dial, answers the loss of that
// connection (bus.ErrRequestLostWithConnection), as the same dial without a proxy does: the
// proxy's own dial error names what failed, and nats.go's ErrNoServers stays in its chain
// (connectTrying), which is what the client reads as its closed connection's loss
// (ensureConnWithContext, lostIfClosed). Once the proxy is closed nothing listens at its address, so
// every dial is refused, which the bus answers only once its ten attempts have run out, about ten
// seconds on the wall clock. The answer still names the proxy's address. Reconnected matches it
// once the proxy serves again at that address (testsocks5's Reopen), and when it returns the client
// is connected and the proxy has accepted a connection since it served again: the row reads both
// before its next call, which would dial a connection of its own. The call made then succeeds
// through the proxy. Every wait is the test's own deadline (testwait).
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
	proxy.Close()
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
	proxy.Reopen(t)
	if !bus.Reconnected(testwait.Context(t), err) {
		t.Fatalf("Reconnected did not match %v once the proxy served again", err)
	}
	if !client.Connected() {
		t.Fatal("Reconnected answered true and the client is not connected")
	}
	if now := proxy.Accepted(); now <= accepted {
		t.Fatalf("the proxy accepted no connection between serving again and Reconnected's answer (%d before, %d now), so the client did not reconnect through it", accepted, now)
	}
	if _, err := client.SubscribeCore(subject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("the subscribe made once the client reconnected through the proxy answered %v", err)
	}
}
