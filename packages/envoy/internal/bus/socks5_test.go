package bus_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unresolvable is the server every proxied case names: a host name that resolves nowhere, so only a
// proxy that ignores the name reaches the server.
const unresolvable = "nats.example.test:4222"

// waitForTunnels waits until the proxy relays exactly open tunnels (testsocks5.Tunnels), each one
// the tunnel of a request it received at index from or later, and returns how many requests it had
// received by then. Given connected, it holds only while connected reports the step's connection
// up, which it reads before the tunnels, so the tunnel that connection opened before its handshake
// is in the read. Every request the proxy has received must be want, at every read: a request for
// another server, or one handed an address in place of the name the URL spells, fails the row at
// once.
//
// A row counts open tunnels and not requests, since a failed dial or handshake can add a request on
// correct code. The SOCKS5 dialer bounds each dial through the proxy by the bus's connect timeout
// (connectTimeout, 5 s by default; socks5Proxy), and nats.go bounds each handshake by the same timeout
// (options). These rows set WithConnectTimeout to the test's own give-up at construction, owning
// the initial dial and handshake and each fresh replacement. A failed try is tried again
// (connectTrying, nats.go's reconnect), each try with a request of its own.
// A failed try leaves its request but no open tunnel: the SOCKS5 dialer closes the
// socket of a dial it gives up, nats.go closes the socket of a connect whose handshake failed, and
// the proxy closes the tunnel once it has read that close, which this waits for. A reconnect in
// place is the exception: nats.go leaves the socket of one whose handshake failed to the garbage
// collector (severableDialer), so before reconnecting in place a row also gives its existing
// connection's later handshakes the test's own bound (testnats.OwnConnectTimeout).
// That post-connect change cannot own the initial dial.
//
// What this cannot tell apart: a client that hands the proxy a request it does not need, drops it
// at once and connects over the next looks the same as a correct retry after a try a bound ended.
func waitForTunnels(t *testing.T, proxy *testsocks5.Server, want testsocks5.Request, open, from int, connected func() bool) int {
	t.Helper()
	what := fmt.Sprintf("the proxy to relay exactly %d open tunnels, each of a request from index %d on", open, from)
	if connected != nil {
		what += ", with the step's connection up"
	}
	tunnels := testwait.Until(t, what, func() ([]testsocks5.Tunnel, bool) {
		up := connected == nil || connected()
		tunnels := proxy.Tunnels()
		if i := slices.IndexFunc(tunnels, func(tunnel testsocks5.Tunnel) bool { return tunnel.Request != want }); i >= 0 {
			t.Fatalf("the proxy received request %d %+v, want every one %+v; every request with its tunnel: %+v", i, tunnels[i].Request, want, tunnels)
		}
		opened, since := 0, 0
		for i, tunnel := range tunnels {
			if tunnel.Open {
				opened++
				if i >= from {
					since++
				}
			}
		}
		return tunnels, up && opened == open && since == open
	})
	return len(tunnels)
}

// requireNoRequestSince fails the row unless the proxy has received exactly n requests, the count
// the row read at since, a moment at which the step's connection was up: its connect had returned,
// nats.go had reconnected it in place, or the client had installed it (waitForTunnels returns the
// count it read at the last two). No try is in flight from such a moment, so no bound of the real
// clock can end one, and correct code hands the proxy no request until the row's next step.
func requireNoRequestSince(t *testing.T, proxy *testsocks5.Server, n int, since string) {
	t.Helper()
	if got := proxy.Requests(); len(got) != n {
		t.Fatalf("the proxy received %d requests since %s, want none; every request: %+v", len(got)-n, since, got)
	}
}

// reconnectedSince reads conn's count of reconnects and returns a report of whether nats.go has
// reconnected conn in place since then and conn is connected again. nats.go counts a reconnect once
// its dial has connected, before the handshake (nats.go v1.55.0 doReconnect), and reads connected
// only once a handshake has succeeded, so the two read in that order mean a redial's handshake is
// done.
func reconnectedSince(conn *natsgo.Conn) func() bool {
	before := conn.Stats().Reconnects
	return func() bool { return conn.Stats().Reconnects > before && conn.IsConnected() }
}

// requestFor is the request the proxy is handed for a connection to server, host:port as the URL
// spells it: an IPv4 address as one (0x01), an IPv6 address as one (0x04), and any other host as a
// name (0x03), unresolved.
func requestFor(server string) testsocks5.Request {
	host, _, _ := net.SplitHostPort(server)
	request := testsocks5.Request{AddressType: 0x03, Address: server}
	if ip := net.ParseIP(host); ip.To4() != nil {
		request.AddressType = 0x01
	} else if ip != nil {
		request.AddressType = 0x04
	}
	return request
}

// lookupOf is a connect's environment (WithEnvironment, Dial's environment) holding values and
// nothing else.
func lookupOf(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, set := values[key]
		return value, set
	}
}

// proxied is the environment of a run that sends NATS through the proxy at address and says it
// means another machine's NATS, as every deployment that sets a proxy does.
func proxied(address string) func(string) (string, bool) {
	return lookupOf(map[string]string{bus.SOCKS5ProxyEnvVar: address, bus.AllowRemoteEnvVar: "1"})
}

// connectOnClock is bus.CallOnDialClock for a connect that returns only its error: it runs
// connect, a connect whose waits run on clock, its dial clock (bus.WithDialClock), on a goroutine of
// its own, and returns its error once it has returned. Until then it moves clock to each wait the
// connect arms on it, once the connect has armed it: the wait after each failed dial, the last one
// included. So the connect makes every dial and waits out every wait it would make on the wall
// clock, and the row waits out none of them.
func connectOnClock(t *testing.T, clock *clocktest.Fake, what string, connect func() error) error {
	t.Helper()
	_, err := bus.CallOnDialClock(t, clock, what, func() (struct{}, error) { return struct{}{}, connect() })
	return err
}

// hostOf is the host:port of the server uri names.
func hostOf(t *testing.T, uri string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the test server's URL %q: %v", uri, err)
	}
	return parsed.Host
}

// withHost is uri, with its account's user, naming host (host:port) as its server.
func withHost(t *testing.T, uri, host string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the test server's URL %q: %v", uri, err)
	}
	parsed.Host = host
	return parsed.String()
}

// clientConnect is bus.Connect or bus.ConnectOwningStream.
type clientConnect func([]string, ...bus.ConnectOption) (*bus.Client, error)

// Every connection the bus makes with a proxy set goes through the proxy, which is handed the
// server's host name as the URL spells it, unresolved: the first, nats.go's reconnect in place, and
// for a Client the replacement its recovery dials once the connection is closed. The name resolves
// nowhere, so a connection that went around the proxy would reach nothing.
//
// At each step the row waits for the proxy to relay exactly one open tunnel, the step's
// connection's, with every request it has received naming the server (waitForTunnels): once the
// connect has returned; after the drop, once nats.go reports the connection reconnected in place
// (reconnectedSince); and after the close, once the client is connected over a connection other
// than the one closed. From then until the step's round trip has come back, the proxy receives no
// request (requireNoRequestSince). The row counts no requests besides: a failed dial or handshake
// on correct code can hand the proxy one more request, and waitForTunnels says why that failure
// cannot change what the row reads instead. So a client that hands the proxy a request it
// does not need, drops it at once and connects over the next passes the row, as a correct retry
// after a failed try does. Initial and fresh replacement dials and handshakes take the test's
// give-up through WithConnectTimeout at construction. Before reconnecting in place, the row also
// gives the existing connection's later handshakes the test's own bound (testnats.OwnConnectTimeout),
// since nats.go leaves the socket of a reconnect whose handshake failed open.
//
// nats.go waits bus.ShortReconnectWait, not the bus's second, before it redials in place
// (WithReconnectWait): the row waits for the reconnect and reads no duration. A round trip
// publishes its marker again at each ask until the marker comes back, since a publish made before
// the server holds the subscription again is lost, and reads what has come back so far without
// waiting for more.
//
// A client's round trip publishes on a role lane, over core NATS: Publish arms its bound
// (publishBound) on the client's clock (WithClock), and the core publish under it arms it there
// again as the window its flush waits for the server's answer within (PublishCoreContext). That
// clock is a fake whose moment stands still and that nothing moves before the test's give-up
// (clocktest.New, bus.MovedAtTheGiveUp), so no bound ends a publish before the server has answered
// its flush. The row needs none of the client's timers to fire: nats.go's redial waits on nats.go's
// own timer, and the recovery that dials the replacement makes its first attempt at once, waiting
// on the client's clock only after an attempt that failed (recoverUntilHealthy).
func TestSOCKS5ProxyCarriesEveryConnectionWithTheHostUnresolved(t *testing.T) {
	t.Parallel()
	want := testsocks5.Request{AddressType: 0x03, Address: unresolvable}
	for name, connect := range map[string]clientConnect{"Connect": bus.Connect, "ConnectOwningStream": bus.ConnectOwningStream} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			fake := testsocks5.Start(t, hostOf(t, uri))
			client, err := connect([]string{withHost(t, uri, unresolvable)}, bus.Answered(t, bus.WithEnvironment(proxied(fake.Addr)), bus.WithReconnectWait(bus.ShortReconnectWait), bus.WithClock(bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))), bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			t.Cleanup(client.Close)
			connected := len(fake.Requests())
			waitForTunnels(t, fake, want, 1, 0, nil)
			testnats.OwnConnectTimeout(t, client.Conn)

			const topic = "notifications.role.socks5"
			received := make(chan []byte, 64)
			if _, err := client.SubscribeCore(topic, func(msg *natsgo.Msg) { received <- msg.Data }); err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			roundTrip := func(marker string) {
				t.Helper()
				envelope := roleEnvelope(topic)
				envelope.EventID = marker
				waitFor(t, "a core publish to come back through the proxy "+marker, func() bool {
					for {
						select {
						case data := <-received:
							if bytes.Contains(data, []byte(marker)) {
								return true
							}
						default:
							_ = client.Publish(envelope)
							return false
						}
					}
				})
			}
			roundTrip("after-the-first-connect")
			requireNoRequestSince(t, fake, connected, "the connect returned")

			from, conn := len(fake.Requests()), client.Conn
			reconnected := reconnectedSince(conn)
			fake.DropAll()
			connected = waitForTunnels(t, fake, want, 1, from, reconnected)
			roundTrip("after-the-reconnect-in-place")
			requireNoRequestSince(t, fake, connected, "nats.go reconnected in place")

			// A connection nats.go has closed is replaced by the client's recovery, which dials
			// with the same proxy.
			from = len(fake.Requests())
			conn.Close()
			connected = waitForTunnels(t, fake, want, 1, from, func() bool {
				replacement := client.ConnectedConn()
				return replacement != nil && replacement != conn
			})
			roundTrip("after-the-replacement")
			requireNoRequestSince(t, fake, connected, "the client installed the replacement")
		})
	}

	t.Run("Dial", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		fake := testsocks5.Start(t, hostOf(t, uri))
		conn, err := bus.Dial("socks5-test", []string{withHost(t, uri, unresolvable)}, proxied(fake.Addr), bus.WithReconnectWait(bus.ShortReconnectWait), bus.WithConnectTimeout(bus.UntilGiveUp(t)))
		if err != nil {
			t.Fatalf("dial through the proxy: %v", err)
		}
		t.Cleanup(conn.Close)
		connected := len(fake.Requests())
		waitForTunnels(t, fake, want, 1, 0, nil)
		testnats.OwnConnectTimeout(t, conn)

		const subject = "socks5.dial"
		received := make(chan *natsgo.Msg, 64)
		if _, err := conn.ChanSubscribe(subject, received); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		roundTrip := func(marker string) {
			t.Helper()
			waitFor(t, "a publish to come back through the proxy "+marker, func() bool {
				for {
					select {
					case msg := <-received:
						if string(msg.Data) == marker {
							return true
						}
					default:
						_ = conn.Publish(subject, []byte(marker))
						return false
					}
				}
			})
		}
		roundTrip("after-the-first-connect")
		requireNoRequestSince(t, fake, connected, "the dial returned")

		from := len(fake.Requests())
		reconnected := reconnectedSince(conn)
		fake.DropAll()
		connected = waitForTunnels(t, fake, want, 1, from, reconnected)
		roundTrip("after-the-reconnect-in-place")
		requireNoRequestSince(t, fake, connected, "nats.go reconnected in place")
	})
}

// Handed a name this machine resolves, the bus still hands the proxy the name, never an address:
// nats.go resolves a URL's host itself unless told not to, and the address it found would reach
// nothing through a proxy that knows names this machine's resolver does not. Once the connect has
// returned, the proxy relays exactly one open tunnel, every request it has received is the name,
// and it receives no request while the row waits for that tunnel. The row counts open tunnels and
// not requests, since a failed dial or handshake can add a request on correct code
// (waitForTunnels says why it cannot change an open tunnel), so a client that hands the proxy a
// request it does not need, drops it at once and connects over the next passes the row, as a
// correct retry does.
func TestSOCKS5ProxyIsHandedANameTheResolverKnows(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	server := hostOf(t, uri)
	_, port, err := net.SplitHostPort(server)
	if err != nil {
		t.Fatalf("read the test server's port from %s: %v", server, err)
	}
	fake := testsocks5.Start(t, server)
	client, err := bus.Connect([]string{withHost(t, uri, net.JoinHostPort("localhost", port))}, bus.Answered(t, bus.WithEnvironment(proxied(fake.Addr)), bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	connected := len(fake.Requests())
	waitForTunnels(t, fake, testsocks5.Request{AddressType: 0x03, Address: "localhost:" + port}, 1, 0, nil)
	requireNoRequestSince(t, fake, connected, "the connect returned")
}

// A connect handed an environment that does not set the proxy dials the server directly, whatever
// the process environment names; one left on the process environment goes through the proxy it
// names: once that connect has returned, the proxy relays exactly one open tunnel, every request
// it has received is for the server as its URL spells it, and it receives no request while the row
// waits for that tunnel. The row counts open tunnels and not requests, since a failed dial or
// handshake can add a request on correct code (waitForTunnels says why it cannot change an open
// tunnel), so a client that hands the proxy a request it does not need, drops it at once and
// connects over the next passes the row, as a correct retry does. The connect's own lookup decides,
// never the process environment beside it.
func TestNoProxyIsDialedWhenTheSettingIsUnset(t *testing.T) {
	// Not parallel: it sets ENVOY_NATS_SOCKS5_PROXY and ENVOY_ALLOW_REMOTE_NATS on the process
	// environment (t.Setenv), the very thing a connect's own lookup is held apart from and the one
	// a connect handed no lookup reads.
	uri := testnats.URL(t)
	server := hostOf(t, uri)
	_, serverPort, err := net.SplitHostPort(server)
	if err != nil {
		t.Fatalf("read the test server's port from %s: %v", server, err)
	}
	fake := testsocks5.Start(t, server)
	t.Setenv(bus.SOCKS5ProxyEnvVar, fake.Addr)

	direct, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithEnvironment(lookupOf(nil)), bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
	if err != nil {
		t.Fatalf("connect with no proxy handed: %v", err)
	}
	t.Cleanup(direct.Close)
	if _, port, err := net.SplitHostPort(direct.Conn.ConnectedAddr()); err != nil || port != serverPort {
		t.Fatalf("connected to %s (%v), want the NATS server's own port %s", direct.Conn.ConnectedAddr(), err, serverPort)
	}
	if accepted := fake.Accepted(); accepted != 0 {
		t.Fatalf("the proxy the process environment names accepted %d connections, want none", accepted)
	}

	// The same connect on the process environment goes through the proxy it names.
	t.Setenv(bus.AllowRemoteEnvVar, "1")
	throughProxy, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
	if err != nil {
		t.Fatalf("connect on the process environment: %v", err)
	}
	t.Cleanup(throughProxy.Close)
	connected := len(fake.Requests())
	if got := throughProxy.Conn.ConnectedAddr(); got != fake.Addr {
		t.Fatalf("connected to %s, want the proxy %s", got, fake.Addr)
	}
	waitForTunnels(t, fake, requestFor(server), 1, 0, nil)
	requireNoRequestSince(t, fake, connected, "the connect on the process environment returned")
	// The count the direct connect read as zero counts this one, so a direct connect that dialled
	// the proxy too would have shown there.
	if accepted := fake.Accepted(); accepted < 1 {
		t.Fatalf("the proxy accepted %d connections after a connect through it, want at least 1", accepted)
	}
}

// A connect through the proxy that fails names the setting and the proxy's address, whatever the
// failure: a proxy nothing listens on, which nats.go answers with its bare ErrNoServers ("nats: no
// servers available for connection") so the dial's own error is named too; a proxy that closes the
// connection without answering; and a proxy that answers the request "host unreachable". nats.go
// hands back the last two as the dial's error, which names the proxy's address and not the
// setting. Each connect makes the bus's ten attempts, a wait after each, on a dial clock of the
// row's own (WithDialClock) that the row moves past each wait once the connect has armed it
// (connectOnClock); the subtests run in parallel. Every proxy is a loopback address: nothing is
// looked up. The proxy nothing listens on is a port the test holds refusing (testport.Refused),
// and the silent proxy relays to that same port, so no other process can answer there.
func TestAFailedConnectThroughAProxyNamesIt(t *testing.T) {
	t.Parallel()
	urls := []string{"nats://" + unresolvable}
	refused := testport.Refused(t)
	silent := testsocks5.Start(t, refused)
	unreachable := testsocks5.StartRefusing(t, 0x04)
	for _, proxy := range []struct {
		name, address string
		also          []string
	}{
		{"nothing listens", refused, []string{"connection refused"}},
		{"closes without answering", silent.Addr, nil},
		{"answers host unreachable", unreachable.Addr, []string{"host unreachable"}},
	} {
		for name, connect := range map[string]func(address string, clock *clocktest.Fake) error{
			"Connect": func(address string, clock *clocktest.Fake) error {
				client, err := bus.Connect(urls, bus.WithEnvironment(proxied(address)), bus.WithDialClock(clock), bus.WithConnectTimeout(bus.UntilGiveUp(t)))
				if err == nil {
					client.Close()
				}
				return err
			},
			"Dial": func(address string, clock *clocktest.Fake) error {
				conn, err := bus.Dial("socks5-test", urls, proxied(address), bus.WithDialClock(clock), bus.WithConnectTimeout(bus.UntilGiveUp(t)))
				if err == nil {
					conn.Close()
				}
				return err
			},
		} {
			t.Run(proxy.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				clock := clocktest.New(time.Now())
				err := connectOnClock(t, clock, name+" through a proxy that "+proxy.name, func() error {
					return connect(proxy.address, clock)
				})
				if err == nil {
					t.Fatalf("%s through a proxy that %s succeeded", name, proxy.name)
				}
				for _, want := range append([]string{bus.SOCKS5ProxyEnvVar, proxy.address}, proxy.also...) {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s error %q does not name %q", name, err, want)
					}
				}
			})
		}
	}
}

// A publish on a closed connection through a dead proxy fails when its own deadline ends, before
// the replacement dial has made its ten attempts, and still names the setting and the proxy's
// address: an operator reads a publish's error first. The deadline is the bus's publishBound, five
// seconds, and the replacement dial waits a second after each failed dial (connectRetryWait), so
// its ten attempts would take ten seconds. The deadline runs on the client's clock (WithClock), one
// fake (clock), and those waits on its dial clock (WithDialClock), a second fake (dialClock). The
// constructor runs through bus.CallOnDialClock, which moves dialClock past each wait the connect
// arms and never moves clock. Once the proxy and the connection are gone, the row moves dialClock
// past each wait the replacement dial arms before the deadline, one to four seconds past dialClock's
// moment then, each once armed and with the publish still waiting; then it stands clock just before
// the deadline, where the publish is still waiting, and moves it to the deadline, where the publish
// ends with the deadline's error.
func TestAPublishWhoseDeadlineEndsFirstNamesTheProxy(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	fake := testsocks5.Start(t, hostOf(t, uri))
	start := time.Now()
	clock := clocktest.New(start)
	dialClock := clocktest.New(start)
	client, err := bus.CallOnDialClock(t, dialClock, "the connect through the proxy", func() (*bus.Client, error) {
		return bus.Connect([]string{withHost(t, uri, unresolvable)}, bus.Answered(t, bus.WithEnvironment(proxied(fake.Addr)), bus.WithClock(clock), bus.WithDialClock(dialClock), bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
	})
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	// The replacement dial's waits are counted from the dial clock's moment once the constructor
	// has returned, which its own waits may have moved.
	dialStart := dialClock.Now()
	// The proxy goes away, then the connection: the publish dials a replacement, and every attempt
	// is refused. The recovery the close starts dials one too, its waits on the same dial clock.
	fake.Close()
	client.Conn.Close()
	published := make(chan error, 1)
	go func() { published <- client.Publish(roleEnvelope("notifications.role.socks5")) }()
	// The publish arms its deadline on clock as it begins, and nothing has moved clock.
	deadline := start.Add(bus.PublishBound)
	clock.AwaitArmedAt(t, "the publish's deadline", deadline)
	for wait := bus.ConnectRetryWait; wait < bus.PublishBound; wait += bus.ConnectRetryWait {
		at := dialStart.Add(wait)
		dialClock.AwaitArmedAt(t, fmt.Sprintf("the replacement dial's wait %s past the dial clock's moment once the connection was gone", wait), at)
		bus.RequireNothingYet(t, published, "the publish's end")
		dialClock.Set(at)
	}
	err = bus.EndsOnlyAt(t, clock, deadline, "the publish's deadline", published)
	if err == nil {
		t.Fatal("a publish through a dead proxy succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("publish error %q is not its deadline's: the replacement dial ran out of attempts first", err)
	}
	for _, want := range []string{bus.SOCKS5ProxyEnvVar, fake.Addr} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("publish error %q does not name %q", err, want)
		}
	}
}

// A proxy address that is not host:port is refused at once, before anything dials, naming the
// setting: a URL, an address with no port, one with no host, ports that are not a port number or
// out of range, whitespace around the value or inside it, an IPv6 address with a zone (every proxy
// a deployment names is loopback, and a zone is free text), a host that is neither an IP address
// nor a DNS name (userinfo, a path, a control byte, an empty label, a label or a name too long),
// and a value set but empty. A failed dial through a proxy names the setting too, so the row tells
// a refusal from a dial by the wait the bus makes after a failed dial: each connect's waits run on
// a dial clock of the row's own that it never moves (WithDialClock), where a connect that dialled
// would wait for good, so "at once" is a connect that returns while that clock stands. The server
// URL is the fake itself, so a connect that ignored the setting and dialled directly would reach it.
func TestAMalformedProxyIsRefusedBeforeAnyDial(t *testing.T) {
	t.Parallel()
	fake := testsocks5.Start(t, "127.0.0.1:1")
	urls := []string{"nats://" + fake.Addr}
	clock := clocktest.New(time.Now())
	connects := map[string]func(func(string) (string, bool)) error{
		"Connect": func(environment func(string) (string, bool)) error {
			client, err := bus.Connect(urls, bus.WithEnvironment(environment), bus.WithDialClock(clock))
			if err == nil {
				client.Close()
			}
			return err
		},
		"Dial": func(environment func(string) (string, bool)) error {
			conn, err := bus.Dial("socks5-test", urls, environment, bus.WithDialClock(clock))
			if err == nil {
				conn.Close()
			}
			return err
		},
	}
	malformed := []string{
		"socks5://127.0.0.1:1055", "127.0.0.1", ":1055", "127.0.0.1:socks", "127.0.0.1:+1",
		"127.0.0.1:0", "127.0.0.1:65536", "",
		" 127.0.0.1:1055", "\t127.0.0.1:1055", "127.0.0.1:1055 ", "127.0.0.1:1055\n", "127.0.0.1 :1055",
		"[fe80::1%eth0]:1055", "[::1%u:hunter2@x]:1055", "[fe80::1%a b]:1055",
		"a\nb:1055", "a\x00b:1055", "user@127.0.0.1:1055", "proxy/path:1055", "proxy..example:1055",
		strings.Repeat("a", 64) + ".example:1055", strings.Repeat("abcdefg.", 32) + "example:1055",
	}
	for _, value := range malformed {
		for name, connect := range connects {
			var err error
			testwait.Returns(t, fmt.Sprintf("%s with %s=%q to be refused while its clock stands: one that dialled waits there", name, bus.SOCKS5ProxyEnvVar, value), func() {
				err = connect(proxied(value))
			})
			if err == nil || !strings.Contains(err.Error(), bus.SOCKS5ProxyEnvVar) {
				t.Fatalf("%s with %s=%q: %v, want a refusal naming %s", name, bus.SOCKS5ProxyEnvVar, value, err, bus.SOCKS5ProxyEnvVar)
			}
		}
	}
	for _, value := range []string{"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:99999999999999999999999"} {
		if err := bus.CheckSOCKS5Proxy(value); err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want the port refused as out of range", value, err)
		}
	}
	if accepted := fake.Accepted(); accepted != 0 {
		t.Fatalf("the server URL accepted %d connections, want none", accepted)
	}
	// A dial to the server URL is counted, so the zero above means no connect dialled it.
	conn, err := net.Dial("tcp", fake.Addr)
	if err != nil {
		t.Fatalf("dial the server URL: %v", err)
	}
	_ = conn.Close()
	waitFor(t, "the server URL to count a dial", func() bool { return fake.Accepted() >= 1 })
}

// A host:port whose host is an IP address without a zone, or a DNS name as Go's resolver reads one
// (underscores allowed, as in a Compose service name), passes the check, as does a port written
// with leading zeros or the highest port.
func TestAWellFormedProxyIsAccepted(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"127.0.0.1:1055", "[::1]:1055", "localhost:1055", "localhost.:1055",
		"127.0.0.1:01055", "127.0.0.1:65535", "proxy.example.test:1080", "tailscale-sidecar:1055",
		"proxy_sidecar:1055", strings.Repeat("a", 63) + ".example:1055",
		strings.Repeat("abcdefg.", 30) + "example.test:1055",
	} {
		if err := bus.CheckSOCKS5Proxy(value); err != nil {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want it accepted", value, err)
		}
	}
}

// A proxy value can carry credentials (an operator who writes it as a URL, as ALL_PROXY settings
// are written, or hides them in an IPv6 zone), and a refusal ends up in the process's log, so no
// refusal prints the value: not the remote-reach refusal of a run that has not opted in, and not
// the address check's.
func TestARefusalNeverPrintsTheProxyValue(t *testing.T) {
	t.Parallel()
	const secret = "hunter2"
	for _, value := range []string{
		"socks5://user:" + secret + "@proxy.example:1080", "user:" + secret + "@127.0.0.1:1055",
		secret + "@127.0.0.1:1055", "[::1%u:" + secret + "@x]:1055", "[fe80::1%a " + secret + "]:1055",
	} {
		if err := bus.CheckSOCKS5Proxy(value); err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("CheckSOCKS5Proxy(%q) = %v, want a refusal that does not print the value", value, err)
		}
		for _, environment := range []map[string]string{
			{bus.SOCKS5ProxyEnvVar: value},
			{bus.SOCKS5ProxyEnvVar: value, bus.AllowRemoteEnvVar: "1"},
		} {
			errs := map[string]error{}
			_, errs["Connect"] = bus.Connect([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(lookupOf(environment)))
			_, errs["ConnectOwningStream"] = bus.ConnectOwningStream([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(lookupOf(environment)))
			_, errs["Dial"] = bus.Dial("socks5-test", []string{"nats://127.0.0.1:1"}, lookupOf(environment))
			for name, err := range errs {
				if err == nil || !strings.Contains(err.Error(), bus.SOCKS5ProxyEnvVar) || strings.Contains(err.Error(), secret) {
					t.Errorf("%s with %v: %v, want a refusal naming %s and not printing the value", name, environment, err, bus.SOCKS5ProxyEnvVar)
				}
			}
		}
	}
}

// printsSome reports whether message carries any eight characters in a row of secret, as written
// or in lower case.
func printsSome(message, secret string) bool {
	for _, s := range []string{secret, strings.ToLower(secret)} {
		for i := 0; i+8 <= len(s); i++ {
			if strings.Contains(message, s[i:i+8]) {
				return true
			}
		}
	}
	return false
}

// A proxy value that holds an nkey seed is refused at once, before anything dials, naming the
// setting and saying it holds a seed, and no refusal prints any of it. A seed is a valid DNS label,
// so `<seed>:1055` and `<seed>.example.test:1055` are host:port, and a connect through either
// would print the value in its dial error, which names the address an operator set. The seed counts
// as the whole value, as a host, as one label of a longer name, inside a longer label, split across
// labels by '.', '-' or '_', in lower case, and of any type (bus.HoldsSeed). The check decodes
// rather than matching a shape: a 58-letter base32 label that is a user seed with one character
// changed, which its checksum catches, is still a proxy address, whole or split across labels, and
// a connect through it dials and fails after the bus's ten attempts, whose waits run on a dial
// clock of the row's own that the row moves past each wait (WithDialClock, connectOnClock). A seed
// row's connects run on a dial clock of its own that it never moves, where a connect that dialled
// would wait after its failed dial for good, so "at once" is a connect that returns while that
// clock stands. The rows run in parallel.
func TestAProxyHoldingAnNkeySeedIsRefused(t *testing.T) {
	t.Parallel()
	seedOf := func(create func() (nkeys.KeyPair, error)) string {
		t.Helper()
		pair, err := create()
		if err != nil {
			t.Fatalf("create an nkey: %v", err)
		}
		seed, err := pair.Seed()
		if err != nil {
			t.Fatalf("read the nkey's seed: %v", err)
		}
		return string(seed)
	}
	user, account := seedOf(nkeys.CreateUser), seedOf(nkeys.CreateAccount)
	lower := strings.ToLower

	for _, row := range []struct{ name, value, seed string }{
		{"the whole value", user, user},
		{"the host", user + ":1055", user},
		{"a label", user + ".example.test:1055", user},
		{"a lower-case label", "sidecar." + lower(user) + ".example.test:1055", user},
		{"an account seed", account + ":1055", account},
		{"a label with a base32 letter after the seed", user + "A.example.test:1055", user},
		{"a label with a base32 letter before an account seed", "x" + account + ".example.test:1055", account},
		{"a lower-case label with a letter after the seed", lower(user) + "b.example.test:1055", user},
		{"split across labels", user[:29] + "." + user[29:] + ":1055", user},
		{"split by a hyphen", user[:20] + "-" + user[20:] + ".example.test:1055", user},
		{"split by an underscore", user[:40] + "_" + user[40:] + ":1055", user},
		{"an account seed split across labels", account[:30] + "." + account[30:] + ":1055", account},
		{"lower case, split across labels", "sidecar." + lower(user[:25]) + "." + lower(user[25:]) + ".example.test:1055", user},
	} {
		t.Run("seed/"+row.name, func(t *testing.T) {
			t.Parallel()
			if err := bus.CheckSOCKS5Proxy(row.value); err == nil || !strings.Contains(err.Error(), "nkey seed") || printsSome(err.Error(), row.seed) {
				t.Errorf("CheckSOCKS5Proxy(%q) = %v, want a refusal saying it holds an nkey seed, printing none of it", row.value, err)
			}
			clock := clocktest.New(time.Now())
			for _, environment := range []map[string]string{
				{bus.SOCKS5ProxyEnvVar: row.value},
				{bus.SOCKS5ProxyEnvVar: row.value, bus.AllowRemoteEnvVar: "1"},
			} {
				errs := map[string]error{}
				testwait.Returns(t, fmt.Sprintf("three connects with %v to be refused while their clock stands: one that dialled waits there", environment), func() {
					_, errs["Connect"] = bus.Connect([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(lookupOf(environment)), bus.WithDialClock(clock))
					_, errs["ConnectOwningStream"] = bus.ConnectOwningStream([]string{"nats://127.0.0.1:1"}, bus.WithEnvironment(lookupOf(environment)), bus.WithDialClock(clock))
					_, errs["Dial"] = bus.Dial("socks5-test", []string{"nats://127.0.0.1:1"}, lookupOf(environment), bus.WithDialClock(clock))
				})
				_, optedIn := environment[bus.AllowRemoteEnvVar]
				for name, err := range errs {
					if err == nil {
						t.Errorf("%s with %v connected, want a refusal", name, environment)
						continue
					}
					if !strings.Contains(err.Error(), bus.SOCKS5ProxyEnvVar) || printsSome(err.Error(), row.seed) {
						t.Errorf("%s with %v: %v, want a refusal naming %s and printing none of the seed", name, environment, err, bus.SOCKS5ProxyEnvVar)
					}
					if optedIn && !strings.Contains(err.Error(), "nkey seed") {
						t.Errorf("%s with %v: %v, want the refusal to say the value holds an nkey seed", name, environment, err)
					}
				}
			}
		})
	}

	changed := byte('A')
	if user[30] == 'A' {
		changed = 'B'
	}
	label := user[:30] + string(changed) + user[31:]
	if _, _, err := nkeys.DecodeSeed([]byte(label)); err == nil {
		t.Fatalf("the control label %s decodes as a seed", label)
	}
	for _, row := range []struct{ name, value string }{
		{"a label that is not a seed", label + ".example.test:1055"},
		{"a label that is not a seed, split across labels", label[:29] + "." + label[29:] + ".example.test:1055"},
	} {
		t.Run("control/"+row.name, func(t *testing.T) {
			t.Parallel()
			if err := bus.CheckSOCKS5Proxy(row.value); err != nil {
				t.Fatalf("CheckSOCKS5Proxy(%q) = %v, want it accepted", row.value, err)
			}
			clock := clocktest.New(time.Now())
			err := connectOnClock(t, clock, "the connect through "+row.value, func() error {
				client, err := bus.Connect([]string{"nats://" + unresolvable}, bus.WithEnvironment(proxied(row.value)), bus.WithDialClock(clock))
				if err == nil {
					client.Close()
				}
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "NATS connect through the SOCKS5 proxy "+bus.SOCKS5ProxyEnvVar+"="+row.value+" failed") {
				t.Fatalf("connect through %s: %v, want the failed dial through it, naming it", row.value, err)
			}
		})
	}
}
