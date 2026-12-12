package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stoppedNATS is a NATS server with JetStream that a test started and then stopped, and its URL:
// the server's relay keeps the URL's port and closes each connection it accepts until the test
// starts the server again (testnats.Server.Start).
func stoppedNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	srv, uri := testnats.Start(t)
	srv.Stop(t)
	return srv, uri
}

// An owning client made while its server is down is returned at once, not connected, and
// reconciles the stream on its first connection: before WithConnectInBackground the constructor
// failed, which ended envoy-dispatch's boot. nats.go dials the server again a reconnect wait after
// each failed attempt, which the client shortens (bus.ShortReconnectWait); the row waits for the
// first connection, then for the stream, read through a JetStream context whose requests wait as
// long as the row's waits do (testnats.MaxWait).
func TestAnOwningClientMadeWhileTheServerIsDownCreatesTheStreamOnItsFirstConnection(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithConnectInBackground(), bus.WithReconnectWait(bus.ShortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect owning the stream while the server is down: %v", err)
	}
	t.Cleanup(client.Close)
	if client.Connected() {
		t.Fatal("a client whose server is down reports itself connected")
	}

	srv.Start(t)
	waitFor(t, "the client's first connection", client.Connected)
	js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	waitFor(t, "the stream the client owns", func() bool {
		_, err := js.StreamInfo(bus.Stream)
		return err == nil
	})
}

// HookedConnectionEvents counts no connection event before an owning client that connects in the
// background has connected, and at least one as soon as that client's first reconcile has
// succeeded. The count rises only after a run of the hooks returned (rewatch), and the reconcile
// is the first hook of such a client (startKeeperOnce). A test that waits for this count waits
// for this client's own work. The stream alone proves less: another writer can leave it holding
// what the test asks of it. nats.go connects the client a shortened reconnect wait after the
// server is back (bus.ShortReconnectWait), and the row waits for the count.
func TestHookedConnectionEventsCountsTheFirstReconcileOfABackgroundClient(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithConnectInBackground(), bus.WithReconnectWait(bus.ShortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect owning the stream while the server is down: %v", err)
	}
	t.Cleanup(client.Close)
	if client.Connected() {
		t.Fatal("a client whose server is down reports itself connected")
	}
	if events := client.HookedConnectionEvents(); events != 0 {
		t.Fatalf("HookedConnectionEvents() before the first connection = %d, want 0", events)
	}

	srv.Start(t)
	waitFor(t, "the client's hooks to cover a connection event", func() bool {
		return client.HookedConnectionEvents() >= 1
	})
	if _, err := client.JS().StreamInfo(bus.Stream); err != nil {
		t.Fatalf("read %s once the hooks had covered a connection event: %v", bus.Stream, err)
	}
}

// A JetStream and a core subscription made before the client's first connection deliver once it
// has connected. The JetStream bind cannot reach the server before then, so it fails and its
// registration stays for the first connection to bind; the core subscription is sent by nats.go
// as it connects, and SubscribeCore returns at once rather than waiting out the outage. nats.go
// connects the client a shortened reconnect wait after the server is back
// (bus.ShortReconnectWait), and the row waits for the connection and then for each delivery.
//
// The publisher's stored publish waits to the test's give-up (PublishWithin on testwait.Context),
// and its bound (publishBound, 5 s) runs on the publisher's acknowledgement clock
// (WithPublishAcknowledgementClock). Its core publishes arm that bound on its own clock
// (WithClock): Publish arms it, and the core publish under it arms it again as the window its
// flush waits for the server's answer within (PublishCoreContext). Both clocks are one fake whose
// moment stands still and that nothing moves before the test's give-up (clocktest.New,
// bus.MovedAtTheGiveUp), which holds every client timer, so no bound ends a publish however long
// the server takes, and the row waits for each to return through the shared wait
// (testwait.Returns), which names a publish that does not. The first connection's bind of the
// JetStream subscription, and every other JetStream request of the row's clients, waits to the
// test's give-up (bus.Answered), since each must be answered.
func TestSubscriptionsMadeBeforeTheFirstConnectionDeliverAfterIt(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	owner.Close()
	srv.Stop(t)

	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithConnectInBackground(), bus.WithReconnectWait(bus.ShortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect while the server is down: %v", err)
	}
	t.Cleanup(client.Close)

	var streamed, core atomic.Int32
	if _, err := subscribeAllNotifications(client, func(msg *natsgo.Msg) {
		streamed.Add(1)
		_ = msg.Ack()
	}); err == nil {
		t.Fatal("a JetStream bind before the first connection reported success")
	}
	const lane = "notifications.role.background-core"
	subscribed := make(chan error, 1)
	go func() {
		_, err := client.SubscribeCore(lane, func(*natsgo.Msg) { core.Add(1) })
		subscribed <- err
	}()
	// The server stays down until the wait ends, so a SubscribeCore that waits for a connection
	// never returns, and the wait names it.
	if err := testwait.Receive(t, "SubscribeCore to return without waiting for a connection the server cannot give", subscribed); err != nil {
		t.Fatalf("a core subscription before the first connection: %v", err)
	}

	srv.Start(t)
	waitFor(t, "the client's first connection", client.Connected)
	fake := bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	publisher, err := bus.ConnectLettingRetries(t, bus.Connect, []string{uri}, bus.Answered(t, bus.WithClock(fake), bus.WithPublishAcknowledgementClock(fake))...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	stored := contracts.Envelope{
		EventID: "evt-before-the-first-connection", Source: "github", SourceEventID: "source-before-the-first-connection",
		Topic:     "notifications.github.acme.widgets.push.branch.main",
		DedupeKey: "before-the-first-connection", IssuedAt: contracts.NowMillis(),
	}
	publishing := testwait.Context(t)
	testwait.Returns(t, "the publisher's stored publish to return, on clocks the row never moves", func() {
		err = publisher.PublishWithin(publishing, stored)
	})
	if err != nil {
		t.Fatalf("publish %s: %v", stored.DedupeKey, err)
	}
	waitFor(t, "the JetStream subscription's delivery", func() bool { return streamed.Load() > 0 })
	// Core NATS keeps nothing for a subscriber the server has not seen yet, and nats.go reports the
	// connection CONNECTED a moment before the server has read the subscriptions it re-sent, so the
	// lane is published to until the subscription has received one.
	waitFor(t, "the core subscription's delivery", func() bool {
		testwait.Returns(t, "the publisher's core publish to the lane to return, on a clock the row never moves", func() {
			_ = publisher.Publish(contracts.Envelope{
				EventID: "evt-core", Source: "agent", SourceEventID: "src-core", Topic: lane,
				DedupeKey: "core-before-the-first-connection", IssuedAt: contracts.NowMillis(),
			})
		})
		return core.Load() > 0
	})
}

// shortAcknowledgementClock bounds the first publish's wait to bound, so a test sees that deadline
// pass without waiting out the five seconds a publish has, and keeps the deadline context it made
// for it, so the test reads, once that publish has returned, whether its deadline had passed. Every
// later publish arms its bound on later, which the row makes a fake whose moment stands still and
// that nothing moves before the test's give-up (clocktest.New, bus.MovedAtTheGiveUp), so no bound
// of its own ends a publish the row needs answered: only the answer does.
type shortAcknowledgementClock struct {
	bound time.Duration
	later *clocktest.Fake
	made  atomic.Pointer[context.Context]
}

func (c *shortAcknowledgementClock) WithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	// The bound under test, not a wait: bound is the first publish's own deadline, which the row
	// makes pass (300 ms) to show the publish ends at it rather than waiting for a connection.
	ctx, cancel := context.WithTimeout(parent, c.bound)
	if !c.made.CompareAndSwap(nil, &ctx) {
		cancel()
		return c.later.WithTimeout(parent, d)
	}
	return ctx, cancel
}

// passed reports whether the deadline of the context c made for the first publish had passed when
// that context ended: the publish cancels it as it returns, so its error is
// context.DeadlineExceeded only when the deadline passed first. It reports false when c made none.
func (c *shortAcknowledgementClock) passed() bool {
	ctx := c.made.Load()
	return ctx != nil && errors.Is((*ctx).Err(), context.DeadlineExceeded)
}

// A publish before the client's first connection waits within its own deadline and then fails, as
// one does while the client reconnects; the same client publishes once its server answers. The
// publish's own deadline is the one its acknowledgement clock arms (shortAcknowledgementClock,
// 300 ms). The bound a publish that names none takes besides (publishBound) runs on the client's
// clock (WithClock), a fake the row moves only once the client has closed, and that nothing else
// moves before the test's give-up (bus.MovedAtTheGiveUp), so nothing but the publish's own deadline
// can end it. The server stays down until the publish has returned, so a publish that waited past
// that deadline for the connection would not return while the row's wait for it lasts
// (testwait.Returns), and that wait fails naming it. The publish that returns fails with
// context.DeadlineExceeded, and the row reads right after it that its deadline had passed, so it
// ended at that deadline and not before. The client's other timers wait on the fake too, and the
// row needs none of them to fire: the server answers each read of the stream's ensure, and the
// client reads no refusal of a credential once it has connected. nats.go connects the client a
// shortened reconnect wait after the server is back (bus.ShortReconnectWait), and the row waits for
// a publish that succeeds. Each publish after the first waits to the test's give-up (PublishWithin
// on testwait.Context) and arms its acknowledgement bound on a fake whose moment stands still and
// that nothing moves before that give-up (shortAcknowledgementClock's later clock), so no bound of
// the bus's ends it: the row waits for each to return through the shared wait (testwait.Returns),
// which names a publish that does not.
func TestAPublishBeforeTheFirstConnectionFailsWithinItsOwnDeadline(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	clientClock := bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	acknowledgements := &shortAcknowledgementClock{bound: 300 * time.Millisecond, later: bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))}
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t,
		bus.WithConnectInBackground(),
		bus.WithClock(clientClock),
		bus.WithReconnectWait(bus.ShortReconnectWait),
		bus.WithPublishAcknowledgementClock(acknowledgements))...)
	if err != nil {
		t.Fatalf("connect while the server is down: %v", err)
	}
	// Cleanups run last-in first-out: once the client has closed, the refusal read's next tick
	// (reportRefusalsUntilConnected) finds the connection closed, and the read returns.
	t.Cleanup(func() { clientClock.Advance(time.Second) })
	t.Cleanup(client.Close)
	envelope := contracts.Envelope{
		EventID: "evt-before-connect", Source: "github", SourceEventID: "src-before-connect",
		Topic:     "notifications.github.acme.widgets.push.branch.main",
		DedupeKey: "publish-before-connect", IssuedAt: contracts.NowMillis(),
	}
	testwait.Returns(t, "the publish before the first connection to return, which one that waits for the connection past its own deadline does not while the server is down", func() {
		err = client.Publish(envelope)
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a publish before the first connection = %v, want its deadline passed", err)
	}
	if !acknowledgements.passed() {
		t.Fatal("the publish before the first connection returned before its own deadline had passed")
	}

	srv.Start(t)
	waitFor(t, "the client's first connection", client.Connected)
	// The stream is reconciled by the first connection's hook, which may still be running.
	publishing := testwait.Context(t)
	waitFor(t, "a publish after the first connection", func() bool {
		var err error
		testwait.Returns(t, "a publish after the first connection to return, on clocks the row does not move", func() {
			err = client.PublishWithin(publishing, envelope)
		})
		return err == nil
	})
}

// Dial with WithConnectInBackground returns a connection that has not connected, and a core
// subscription made on it before it connects relays once it has: envoy-dispatch's agent
// conversation relay takes its viewers' subscriptions on it while the bus is down. nats.go
// connects it a shortened reconnect wait after the server is back (bus.ShortReconnectWait); the
// row waits for the connection, then publishes until the relayed message arrives, each publish
// flushed within the row's own give-up (testnats.Context).
func TestDialInTheBackgroundRelaysACoreSubscriptionMadeBeforeItConnects(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	conn, err := bus.Dial("background-dial-test", []string{uri}, lookupOf(nil), bus.WithConnectInBackground(), bus.WithReconnectWait(bus.ShortReconnectWait))
	if err != nil {
		t.Fatalf("dial while the server is down: %v", err)
	}
	t.Cleanup(conn.Close)
	if conn.IsConnected() {
		t.Fatal("a connection whose server is down reports itself connected")
	}
	const subject = "agent.background-dial.frames"
	var relayed atomic.Int32
	if _, err := conn.Subscribe(subject, func(*natsgo.Msg) { relayed.Add(1) }); err != nil {
		t.Fatalf("subscribe before the connection connects: %v", err)
	}

	srv.Start(t)
	waitFor(t, "the connection's first connection", conn.IsConnected)
	publisher := testnats.Connect(t, uri)
	flushing := testnats.Context(t)
	waitFor(t, "the relayed message", func() bool {
		_ = publisher.Publish(subject, []byte("frame"))
		_ = publisher.FlushWithContext(flushing)
		return relayed.Load() > 0
	})
}

// A configuration error still fails each constructor with WithConnectInBackground, before any
// dial: a seed that is not one, a server that is not this machine's, a SOCKS5 setting that is not
// an address. Only an unreachable or refusing server waits for the background. Each constructor
// reads every setting from the row's own lookup (WithEnvironment, Dial's environment), never from
// the process's environment, so the row runs in parallel. Each constructor's connect waits between
// its tries on a fake the row never moves (WithDialClock), and its own timers on the same fake
// (WithClock), so a constructor that dialled before it refused the setting would not return while
// the row's wait for it lasts (testwait.Returns), which fails the row naming it; one that dialled
// in the background returns a client rather than the refusal, which the check below that wait
// fails.
func TestConfigurationErrorsStillFailTheConstructorInTheBackground(t *testing.T) {
	t.Parallel()
	unmoved := clocktest.New(time.Now())
	local := []string{"nats://127.0.0.1:1"}
	cases := []struct {
		name        string
		urls        []string
		environment map[string]string
		want        string
	}{
		{"an unusable seed", local, map[string]string{"NATS_NKEY_SEED": "hunter2"}, "NATS_NKEY_SEED does not hold a valid nkey seed"},
		{"another machine's server", []string{"nats://nats.example.test:4222"}, nil, bus.ErrRemoteNATS.Error()},
		{"a proxy that is not an address", local, map[string]string{bus.SOCKS5ProxyEnvVar: "127.0.0.1", bus.AllowRemoteEnvVar: "1"}, bus.SOCKS5ProxyEnvVar},
	}
	constructors := map[string]func(urls []string, environment func(string) (string, bool), options ...bus.ConnectOption) error{
		"Connect": func(urls []string, _ func(string) (string, bool), options ...bus.ConnectOption) error {
			client, err := bus.Connect(urls, options...)
			if err == nil {
				client.Close()
			}
			return err
		},
		"ConnectOwningStream": func(urls []string, _ func(string) (string, bool), options ...bus.ConnectOption) error {
			client, err := bus.ConnectOwningStream(urls, options...)
			if err == nil {
				client.Close()
			}
			return err
		},
		"Dial": func(urls []string, environment func(string) (string, bool), _ ...bus.ConnectOption) error {
			conn, err := bus.Dial("background-config-test", urls, environment, bus.WithClock(unmoved), bus.WithDialClock(unmoved), bus.WithConnectInBackground())
			if err == nil {
				conn.Close()
			}
			return err
		},
	}
	for _, tc := range cases {
		for name, construct := range constructors {
			var err error
			environment := lookupOf(tc.environment)
			options := bus.Answered(t, bus.WithEnvironment(environment), bus.WithClock(unmoved), bus.WithDialClock(unmoved), bus.WithConnectInBackground())
			testwait.Returns(t, fmt.Sprintf("%s with %s to fail before any dial: one that dialled first waits on a clock the row never moves", name, tc.name), func() {
				err = construct(tc.urls, environment, options...)
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s with %s: %v, want a refusal naming %q", name, tc.name, err, tc.want)
			}
		}
	}
}

// refusal is the line a client logs for its server's refusal of its credential (logRefusal).
const refusal = "envoy nats authorization refused"

// refusingServer starts a NATS server of the test's own that admits one nkey user, and returns its
// URL, the seed of another user, which it refuses, and a read of how many of that user's attempts
// it has refused so far: nats-server logs each refusal as `authentication error - Nkey "<the user's
// public key>"` (authViolation).
func refusingServer(t *testing.T) (uri, seed string, refusals func() int) {
	t.Helper()
	_, allowed := testnats.User(t)
	seed, refused := testnats.User(t)
	srv, uri := testnats.StartNkeyAuthorizedServer(t, allowed)
	line := fmt.Sprintf("authentication error - Nkey %q", refused)
	return uri, seed, func() int { return strings.Count(srv.Log(), line) }
}

// untilRefusalStands waits until conn holds the server's refusal of its credential as its last
// error for good: the server has refused two of its attempts, the first connect and a reconnect,
// and the error reads as a refusal. nats.go clears that error once, as its reconnect loop begins
// after the first connect failed and so before the reconnect's attempt (doReconnect), and from then
// on each attempt the server refuses sets it again and nothing between two attempts clears it: only
// a dial that fails would, and the server takes every dial. So every read of it after this wait
// sees a refusal.
func untilRefusalStands(t *testing.T, conn *natsgo.Conn, refusals func() int) {
	t.Helper()
	waitFor(t, "the server to refuse a reconnect and nats.go to hold its refusal as the connection's last error", func() bool {
		return refusals() >= 2 && errors.Is(conn.LastError(), natsgo.ErrAuthorization)
	})
}

// A server that refuses the client's credential does not fail the constructor with
// WithConnectInBackground: the client keeps trying, never gives the connection up as nats.go
// otherwise does on a second refusal, and logs the refusal at ERROR once a minute, not once an
// attempt. nats.go reports no refusal before a connection has first connected, so without the
// client's own report the process would sit refused with nothing in its log. The client reads the
// refusal off its connection at each tick of its own clock (reportRefusalsUntilConnected), here a
// fake (WithClock) that nothing but the row moves before the test's give-up (bus.MovedAtTheGiveUp):
// the row moves the fake to a tick only once nats.go holds the refusal for good
// (untilRefusalStands), and then waits for the next tick to be armed, which the read does only once
// it has returned. That read logs the line, unless the first read, at once, already logged the
// first connect's refusal: one line either way. Then the server refuses three more attempts, the
// row moving the fake to a tick after each, and still one line: the throttle's minute runs on a
// clock of the row's own (WithReconnectErrClock), and the read after the row has moved that clock a
// minute logs the second line. nats.go dials again a shortened reconnect wait after each refusal
// (bus.ShortReconnectWait); the server refused attempts after the second refusal, which a client
// that gave its connection up on that one never makes, and the row reads the connection still open.
func TestARefusedCredentialIsLoggedOnceAMinuteAndRetried(t *testing.T) {
	t.Parallel()
	uri, seed, refusals := refusingServer(t)
	logs := captureBusLogs()
	throttle := &reconnectErrClock{now: time.Now()}
	start := time.Now()
	reads := bus.MovedAtTheGiveUp(t, clocktest.New(start))
	name := "refusal-test-" + t.Name()
	// Cleanups run last-in first-out: once the client has closed, the read's next tick finds the
	// connection closed, and the read returns.
	t.Cleanup(func() { reads.Advance(time.Second) })
	client, err := bus.Connect([]string{uri}, bus.Answered(t,
		bus.WithName(name),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithReconnectErrClock(throttle.Now),
		bus.WithClock(reads),
		bus.WithReconnectWait(bus.ShortReconnectWait),
		bus.WithConnectTimeout(bus.UntilGiveUp(t)),
		bus.WithConnectInBackground(),
		bus.WithLogger(logs.logger))...)
	if err != nil {
		t.Fatalf("connect with a refused credential: %v", err)
	}
	t.Cleanup(client.Close)
	tick := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	// read moves the fake to tick n and waits for the tick after it, which the read armed once it
	// had returned.
	read := func(n int) {
		t.Helper()
		reads.Set(tick(n))
		reads.AwaitArmedAt(t, fmt.Sprintf("the refusal read's tick %d, armed once the read at tick %d returned", n+1, n), tick(n+1))
	}

	reads.AwaitArmedAt(t, "the refusal read's first tick, armed once its read at once returned", tick(1))
	untilRefusalStands(t, client.Connection(), refusals)
	read(1)
	if got := logs.count(name, refusal); got != 1 {
		t.Fatalf("%d refusal lines once a read saw the refusal, want 1:\n%s", got, logs.String())
	}
	if line := logs.lineAt("ERROR", refusal); line == "" || !strings.Contains(strings.ToLower(line), "authorization violation") {
		t.Fatalf("the refusal is not an ERROR naming the server's answer:\n%s", logs.String())
	}
	// nats.go retries after each refusal: three more refusals, a read after each, and still one line.
	for n := 2; n <= 4; n++ {
		from := refusals()
		waitFor(t, "the server to refuse another attempt of the credential", func() bool { return refusals() > from })
		read(n)
	}
	if got := logs.count(name, refusal); got != 1 {
		t.Fatalf("%d refusal lines within a minute, want 1:\n%s", got, logs.String())
	}
	if client.Connection().IsClosed() {
		t.Fatal("the client gave its connection up over a refused credential")
	}
	throttle.Advance(time.Minute)
	read(5)
	if got := logs.count(name, refusal); got != 2 {
		t.Fatalf("%d refusal lines once the throttle's minute had passed, want 2:\n%s", got, logs.String())
	}
	if client.Connected() {
		t.Fatal("a client whose credential is refused reports itself connected")
	}
}

// The read of a background connection's refusals of its credential runs on its client's clock
// (reportRefusalsUntilConnected): Connect's client and Dial's connection, each given a fake
// (WithClock) that only the subtest moves before the test's give-up (bus.MovedAtTheGiveUp), arm the
// read's next tick on the fake once their first read, at once, has returned. While the fake stands
// just before that tick, the tick is still pending, no tick after it is armed and no line has come
// beyond what the first read logged, though nats.go holds the refusal for good
// (untilRefusalStands); once the fake reaches it, the read logs the refusal and arms the tick
// after. The throttle's clock (WithReconnectErrClock) is moved a minute before, so that read's
// refusal is logged whether or not the first read logged the first connect's. A client given no
// clock, or nil, reads on the real clock, the one it is left with then (parseConnectOptions), which
// TestWithClockSetsTheClockOfAClientsTimers holds.
func TestABackgroundConnectsRefusalReadRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		connect func(t *testing.T, uri, seed string, options ...bus.DialOption) *natsgo.Conn
	}{
		{"Connect", func(t *testing.T, uri, seed string, options ...bus.DialOption) *natsgo.Conn {
			connectOptions := bus.Answered(t, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(seed)))
			for _, option := range options {
				connectOptions = append(connectOptions, option)
			}
			client, err := bus.Connect([]string{uri}, connectOptions...)
			if err != nil {
				t.Fatalf("connect with a refused credential: %v", err)
			}
			t.Cleanup(client.Close)
			return client.Connection()
		}},
		{"Dial", func(t *testing.T, uri, seed string, options ...bus.DialOption) *natsgo.Conn {
			conn, err := bus.Dial(t.Name(), []string{uri}, testnats.SeedOnly(seed), options...)
			if err != nil {
				t.Fatalf("dial with a refused credential: %v", err)
			}
			t.Cleanup(conn.Close)
			return conn
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri, seed, refusals := refusingServer(t)
			logs := captureBusLogs()
			throttle := &reconnectErrClock{now: time.Now()}
			start := time.Now()
			fake := bus.MovedAtTheGiveUp(t, clocktest.New(start))
			// Cleanups run last-in first-out: once the connection has closed, the read's next tick
			// finds it closed, and the read returns.
			t.Cleanup(func() { fake.Advance(time.Second) })
			conn := row.connect(t, uri, seed,
				bus.WithClock(fake),
				bus.WithReconnectErrClock(throttle.Now),
				bus.WithReconnectWait(bus.ShortReconnectWait),
				bus.WithConnectTimeout(bus.UntilGiveUp(t)),
				bus.WithConnectInBackground(),
				bus.WithLogger(logs.logger))
			next, after := start.Add(time.Second), start.Add(2*time.Second)
			fake.AwaitArmedAt(t, "the refusal read's next tick, armed once its first read returned", next)
			untilRefusalStands(t, conn, refusals)
			throttle.Advance(time.Minute)
			before := logs.count(t.Name(), refusal)

			bus.StandJustBefore(t, fake, next, "the refusal read's next tick")
			if armed := fake.Armed(); slices.ContainsFunc(armed, after.Equal) {
				t.Fatalf("with the fake just before the read's next tick, the fake holds %v, want none after it (%s)", armed, after)
			}
			if got := logs.count(t.Name(), refusal); got != before {
				t.Fatalf("%d refusal lines before the read's next tick, want the %d of the first read:\n%s", got, before, logs.String())
			}
			fake.Set(next)
			fake.AwaitArmedAt(t, "the refusal read's tick after the next, armed once the next read returned", after)
			if got := logs.count(t.Name(), refusal); got != before+1 {
				t.Fatalf("%d refusal lines once the fake reached the read's next tick, want %d:\n%s", got, before+1, logs.String())
			}
		})
	}
}

// A connection whose server stops answering without closing it (packets dropped, no reset) is
// declared lost within seconds with WithSilentCutDetection, and reconnects once the traffic
// moves again. With nats.go's defaults (a ping every two minutes, two outstanding) the client
// would read connected for minutes into the cut. The row reads the pings the client's connection
// runs with: nats.go declares a silent server lost at the ping that would put one more than
// MaxPingsOut out, so at most MaxPingsOut+1 ping intervals into the cut, which must fall within the
// five seconds envoy-dispatch's /healthz has to report the cut in. It then freezes the server's
// relay and waits, through testwait, for the client's report of the cut, its disconnect hook, after
// which the client reads not connected. The pings keep the bus's interval (silentCutPingInterval,
// one second), so that wait takes two to three seconds. Once the relay thaws, nats.go reconnects a
// shortened reconnect wait later (bus.ShortReconnectWait), and the row waits for the connection.
func TestASilentCutIsNoticedWithinSecondsAndHealsWhenTrafficResumes(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithSilentCutDetection(), bus.WithReconnectWait(bus.ShortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	waitFor(t, "the client's connection", client.Connected)
	conn := client.Connection()
	interval, out := conn.Opts.PingInterval, conn.Opts.MaxPingsOut
	if found := interval * time.Duration(out+1); found > 5*time.Second {
		t.Fatalf("the client pings every %s with %d out at most, so it finds a silent cut up to %s into it, past the five seconds /healthz has", interval, out, found)
	}
	cut := make(chan struct{}, 1)
	client.AddDisconnectHook(func() {
		select {
		case cut <- struct{}{}:
		default:
		}
	})

	thaw := srv.Freeze(t)
	// Cleanups run last-in first-out, so this thaw precedes the server's shutdown.
	t.Cleanup(thaw)
	testwait.Receive(t, "the client's report of the silent cut, its disconnect hook", cut)
	if client.Connected() {
		t.Fatal("the client reads connected once it has reported the silent cut, its server's relay still frozen")
	}

	thaw()
	waitFor(t, "the client to reconnect once the traffic moves again", client.Connected)
}
