package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startNATS runs a NATS server for the test and returns it with the connection
// URI. The server is shut down when the test completes.
func startNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	return testnats.Start(t)
}

// waitFor waits for cond, asking it at the shared wait's pace, and fails the test naming desc if it
// never holds. The wait ends on cond, bounded only by the test binary's deadline (testwait.Until):
// each caller waits for a connection, a delivery, a log line or a server's state that a loaded
// machine delays without anything being wrong. A fixed span each caller passed ended about 90 calls
// in this package early on a slow machine before.
func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	testwait.Until(t, desc, func() (struct{}, bool) { return struct{}{}, cond() })
}

// recoveryBackOffs are the back-offs a recovery waits on its client's clock after each failed
// attempt, in order (recoverUntilHealthy): RecoveryFirstBackoff, doubling, up to
// RecoveryMaxBackoff.
var recoveryBackOffs = func() []time.Duration {
	var backOffs []time.Duration
	for d := bus.RecoveryFirstBackoff; ; d = min(d*2, bus.RecoveryMaxBackoff) {
		backOffs = append(backOffs, d)
		if d >= bus.RecoveryMaxBackoff {
			return backOffs
		}
	}
}()

// recoveryMoments holds, for each fake clock waitForRecovery moves, the moments it has seen that
// fake stand at, until the test that first waited on the fake ends. Its mutex guards the map
// alone: a fake's moments are read and written only in the question SetWhen asks, under that
// fake's own lock.
var recoveryMoments = struct {
	sync.Mutex
	stood map[*clocktest.Fake]*[]time.Time
}{stood: map[*clocktest.Fake]*[]time.Time{}}

// momentsStoodOn is clock's entry in recoveryMoments, which the first wait on clock makes and the
// end of t drops.
func momentsStoodOn(t *testing.T, clock *clocktest.Fake) *[]time.Time {
	recoveryMoments.Lock()
	defer recoveryMoments.Unlock()
	stood, kept := recoveryMoments.stood[clock]
	if !kept {
		stood = new([]time.Time)
		recoveryMoments.stood[clock] = stood
		t.Cleanup(func() {
			recoveryMoments.Lock()
			defer recoveryMoments.Unlock()
			delete(recoveryMoments.stood, clock)
		})
	}
	return stood
}

// waitForRecovery waits for cond, as waitFor does, while the client's recovery runs on clock, the
// client's clock (WithClock), which only this moves: at each ask, it moves clock to a back-off the
// recovery has armed. So a recovery whose attempt failed, as one whose run of the hooks the row
// superseded by closing the connection under it, makes its next attempt at once rather than a
// back-off of the wall clock later.
//
// A recovery arms its back-off at a moment the clock stands at, one of recoveryBackOffs later.
// The mover records each polled present and the deadlines pending before a selected move,
// through its target. It keeps those positions back to RecoveryMaxBackoff before the present
// (a back-off armed earlier has fired), and moves to the earliest armed deadline that lies one
// of recoveryBackOffs after one of them. Read from the present alone, a back-off armed before a move
// to another timer at a back-off's offset lies at an offset that is no back-off, and the recovery
// waits on it for ever.
//
// Those moments are clock's, not one wait's (momentsStoodOn). A wait ends once cond holds, and
// cond can hold while the recovery still waits on a back-off: SubOK holds once an attempt has bound
// the subscription, and that attempt's run of the hooks can then fail and arm a back-off. A move
// the wait made to another timer leaves that back-off at an offset from the present that is no
// back-off. A close after the wait starts no recovery while that one runs (recover), so the next
// wait on clock must find that back-off from the moment it was armed at, which only the earlier
// wait saw.
func waitForRecovery(t *testing.T, clock *clocktest.Fake, desc string, cond func() bool) {
	t.Helper()
	stood := momentsStoodOn(t, clock)
	stand := func(at time.Time) {
		if !slices.ContainsFunc(*stood, at.Equal) {
			*stood = append(*stood, at)
		}
	}
	isBackOffEnd := func(end time.Time) bool {
		return slices.ContainsFunc(*stood, func(at time.Time) bool { return slices.Contains(recoveryBackOffs, end.Sub(at)) })
	}
	waitFor(t, desc, func() bool {
		if cond() {
			return true
		}
		clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			stand(now)
			*stood = slices.DeleteFunc(*stood, func(at time.Time) bool { return now.Sub(at) > bus.RecoveryMaxBackoff })
			end := slices.IndexFunc(armed, isBackOffEnd)
			if end < 0 {
				return now, false
			}
			for _, passed := range armed[:end+1] {
				stand(passed)
			}
			return armed[end], true
		})
		return false
	})
}

// callbackDispatchersIdle reports whether at least one nats.go callback dispatcher runs in the
// process, every one of them waits for a callback (sync.Cond.Wait), and no connection's writer of
// its callbacks' lines runs (bus.CallbackLinesWriterName), read from one dump of every goroutine
// (traceState): a closed connection's dispatcher runs every callback its close queued, and then
// returns, while the caller's live connection keeps its own dispatcher running, and a writer ends
// once it has written every line the callbacks handed it. Requiring at least one match keeps a
// renamed nats.go method from making the wait pass at once.
func callbackDispatchersIdle() bool {
	dispatchers := 0
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, bus.CallbackLinesWriterName+"(") {
			return false
		}
		if !strings.Contains(trace, ".(*asyncCallbacksHandler).asyncCBDispatcher(") {
			continue
		}
		dispatchers++
		if traceState(trace) != "sync.Cond.Wait" {
			return false
		}
	}
	return dispatchers > 0
}

// callbackLinesWritten reports whether no connection's writer of its callbacks' lines runs
// (bus.CallbackLinesWriterName), read from one dump of every goroutine: a writer ends once it has
// written every line its connection's callbacks handed it.
func callbackLinesWritten() bool {
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, bus.CallbackLinesWriterName+"(") {
			return false
		}
	}
	return true
}

// subscriptionsOn lists the subscriptions the server srv runs holds that a message published to
// subject reaches, each as its subject and connection, read from its monitoring endpoint (/subsz).
func subscriptionsOn(t *testing.T, srv *testnats.Server, subject string) []string {
	t.Helper()
	endpoint := srv.MonitorURL() + "/subsz?subs=1&test=" + url.QueryEscape(subject)
	response, err := http.Get(endpoint)
	if err != nil {
		t.Fatalf("read %s: %v", endpoint, err)
	}
	defer response.Body.Close()
	var subsz struct {
		Subscriptions []struct {
			Subject string `json:"subject"`
			CID     uint64 `json:"cid"`
		} `json:"subscriptions_list"`
	}
	if err := json.NewDecoder(response.Body).Decode(&subsz); err != nil {
		t.Fatalf("decode the subscriptions on %s: %v", subject, err)
	}
	held := make([]string, 0, len(subsz.Subscriptions))
	for _, subscription := range subsz.Subscriptions {
		held = append(held, fmt.Sprintf("%s (connection %d)", subscription.Subject, subscription.CID))
	}
	return held
}

// awaitOneSubscriptionOn waits until the server srv runs holds exactly one subscription on subject:
// a connection the client closed or lost keeps its subscriptions listed until the server reads the
// close, and a subscription the client holds twice keeps two listed for good.
func awaitOneSubscriptionOn(t *testing.T, srv *testnats.Server, subject string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to hold one subscription on %s", subject), func() ([]string, bool) {
		held := subscriptionsOn(t, srv, subject)
		return held, len(held) == 1
	})
}

// awaitMarkerAfterDelivery stands in for a span that watches for a second copy of a message a
// durable delivered on deliverSubject, by state and a later marker: the server holds one
// subscription on deliverSubject (awaitOneSubscriptionOn), so the durable's deliveries reach one
// handler, one at a time and in the stream's order, and publish then sends a marker after the
// message, which markers counts. Once the marker is in, nothing delivers the message again before
// its ack wait, so the count of its copies the caller reads next is final.
func awaitMarkerAfterDelivery(t *testing.T, srv *testnats.Server, deliverSubject string, publish func() error, markers *atomic.Int32) {
	t.Helper()
	awaitOneSubscriptionOn(t, srv, deliverSubject)
	if err := publish(); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	waitFor(t, "the marker published after the message to reach the handler", func() bool { return markers.Load() >= 1 })
}

// deliverSubjectOf is the subject the durable named durable delivers to, read from its info.
func deliverSubjectOf(t *testing.T, client *bus.Client, durable string) string {
	t.Helper()
	info, err := client.JS().ConsumerInfo(bus.Stream, durable)
	if err != nil {
		t.Fatalf("read the durable %s: %v", durable, err)
	}
	if info.Config.DeliverSubject == "" {
		t.Fatalf("the durable %s delivers to no subject", durable)
	}
	return info.Config.DeliverSubject
}

// failIfReturned fails t at once when answered holds the answer of call, and prints that answer.
// call runs on a goroutine of the test, and only while it runs does it make the fact the row waits
// for (what). So a wait for that fact calls this before each reading: a call that has returned
// makes no more of it, and a wait that read the fact alone would run on until testwait gives up
// near the test binary's deadline, naming what and not the answer. An answer that is a struct
// keeps its error in an exported field: fmt prints the text of an error it reaches through an
// exported field, and only the address of one it reaches through an unexported field.
func failIfReturned[A any](t *testing.T, call, what string, answered <-chan A) {
	t.Helper()
	select {
	case answer := <-answered:
		t.Fatalf("%s returned before %s, and answered %+v", call, what, answer)
	default:
	}
}

func subscribeAllNotifications(client *bus.Client, handler natsgo.MsgHandler, opts ...natsgo.SubOpt) (*natsgo.Subscription, error) {
	subOpts := append([]natsgo.SubOpt{
		natsgo.BindStream(bus.Stream),
		natsgo.ConsumerFilterSubjects(bus.StreamSubjects()...),
	}, opts...)
	return client.Subscribe("", handler, subOpts...)
}

// TestSubOK_NoSubscription verifies SubOK is false when no subscription exists.
func TestSubOK_NoSubscription(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	if client.SubOK() {
		t.Fatal("SubOK should be false without a subscription")
	}
}

// Publish bounds its wait for a replacement connection when NATS is gone by publishBound, and ends
// at that bound rather than after the replacement dial's ten tries, whose waits after each refused
// dial (connectRetryWait) add up to twice the bound. The bound runs on the client's clock, one fake
// (clock) given as WithClock and as WithPublishAcknowledgementClock, for the JetStream path's own
// bound, and those waits on its dial clock (WithDialClock), a second fake (dialClock). The
// constructor runs through bus.CallOnDialClock, which moves dialClock past each wait the connect
// arms and never moves clock, where the start's read limits and hang guard run. Once NATS is gone,
// the row moves dialClock past each wait the replacement dial arms before the bound, one to four
// seconds past dialClock's moment then, each once armed and with the publish still waiting; then it
// stands clock just before the bound, where the publish is still waiting, and moves it to the bound,
// where the publish ends with the bound's error. The recovery the close starts dials a replacement
// too, its waits on the same dial clock.
func TestPublishBoundsReconnectWhenNATSUnavailable(t *testing.T) {
	t.Parallel()
	// Publish routes each topic to its transport (bus.Client.UsesCoreTransport), so both cases are
	// the one call a caller makes.
	cases := []struct {
		name  string
		topic string
	}{
		{name: "jetstream", topic: "notifications.github.acme.widgets.timeout"},
		{name: "core", topic: "notifications.role.legion-timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := startNATS(t)
			start := time.Now()
			clock := clocktest.New(start)
			dialClock := clocktest.New(start)
			testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
			client, err := bus.CallOnDialClock(t, dialClock, "the constructor", func() (*bus.Client, error) {
				return bus.Connect([]string{uri}, bus.Answered(t, bus.WithClock(clock), bus.WithPublishAcknowledgementClock(clock), bus.WithDialClock(dialClock))...)
			})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			// The replacement dial's waits are counted from the dial clock's moment once the
			// constructor has returned, which its own waits may have moved.
			dialStart := dialClock.Now()

			srv.Terminate(t)
			client.Conn.Close()

			result := make(chan error, 1)
			go func() {
				result <- client.Publish(contracts.Envelope{
					EventID:        "evt-publish-reconnect-timeout-" + tc.name,
					Source:         "agent",
					SourceEventID:  "source-publish-reconnect-timeout-" + tc.name,
					Topic:          tc.topic,
					DedupeKey:      "publish-reconnect-timeout-" + tc.name,
					IssuedAt:       contracts.NowMillis(),
					PayloadSummary: "timeout",
					TraceID:        "trace-publish-reconnect-timeout-" + tc.name,
				})
			}()

			// Publish arms its bound on clock as it begins, and the path under it arms one of its
			// own (PublishCoreContext, or the stored publish's acknowledgement bound), so two are
			// due then. Nothing has moved clock.
			deadline := start.Add(bus.PublishBound)
			clock.AwaitArmedCountAt(t, "the publish's bounds", deadline, 2)
			for wait := bus.ConnectRetryWait; wait < bus.PublishBound; wait += bus.ConnectRetryWait {
				at := dialStart.Add(wait)
				dialClock.AwaitArmedAt(t, fmt.Sprintf("the replacement dial's wait %s past the dial clock's moment once NATS was gone", wait), at)
				bus.RequireNothingYet(t, result, "the publish's end")
				dialClock.Set(at)
			}
			err = bus.EndsOnlyAt(t, clock, deadline, "the publish's bound", result)
			if err == nil {
				t.Fatal("publish unexpectedly succeeded without NATS")
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("publish error %q is not its bound's: the replacement dial ended it first", err)
			}
		})
	}
}

func TestCoreSubscriptionRestoresAfterConnectionRecovery(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()

	var received atomic.Int32
	_, err = client.SubscribeCore("notifications.role.recovery", func(*natsgo.Msg) {
		received.Add(1)
	})
	if err != nil {
		t.Fatalf("subscribe core role lane: %v", err)
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush core publisher: %v", err)
	}

	client.Conn.Close()
	waitFor(t, "core role subscription to recover", func() bool {
		if err := publisher.Publish("notifications.role.recovery", []byte("recovered")); err != nil {
			t.Fatalf("publish to recovered core role lane: %v", err)
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush recovered core role publish: %v", err)
		}
		return received.Load() > 0
	})
}

// CoreSubOK answers for the core subscription the client holds now. After the client replaces a
// closed connection, the handle SubscribeCore returned stays invalid for good while the replacement
// the recovery bound delivers, and CoreSubOK must report the replacement: read from the returned
// handle, a recovered lane would read inactive forever.
func TestCoreSubOKReportsTheReplacementAfterTheClientReplacesAClosedConnection(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()

	if client.CoreSubOK() {
		t.Fatal("CoreSubOK is true before SubscribeCore")
	}
	var received atomic.Int32
	const subject = "notifications.team.core-sub-ok"
	returned, err := client.SubscribeCore(subject, func(*natsgo.Msg) { received.Add(1) }, "core-sub-ok")
	if err != nil {
		t.Fatalf("subscribe core: %v", err)
	}
	if !client.CoreSubOK() {
		t.Fatal("CoreSubOK is false after SubscribeCore")
	}

	client.Conn.Close()
	waitFor(t, "the client to bind a replacement core subscription", client.CoreSubOK)
	if returned.IsValid() {
		t.Fatal("the handle SubscribeCore returned is still valid after its connection closed; the test proves nothing")
	}
	waitFor(t, "the replacement core subscription to deliver", func() bool {
		if err := publisher.Publish(subject, []byte("recovered")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush: %v", err)
		}
		return received.Load() > 0
	})
}

// While a listener waits out the task that holds its durable, its JetStream subscription is
// registered but unbound and its core role lane already delivers. A recovery onto a new connection
// in that window must restore the role lane though the durable still refuses the bind: the role
// lane is a queue member a role message can be handed to, and nothing else re-subscribes it.
func TestACoreSubscriptionRecoversWhileTheJetStreamOneCannotBind(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()
	waitOutHeldDurable(t, client, uri)

	var received atomic.Int32
	if _, err := client.SubscribeCore("notifications.role.held-durable", func(*natsgo.Msg) { received.Add(1) }); err != nil {
		t.Fatalf("subscribe core role lane: %v", err)
	}

	client.Conn.Close()
	waitFor(t, "core role subscription to recover beside a durable that refuses the bind", func() bool {
		if err := publisher.Publish("notifications.role.held-durable", []byte("recovered")); err != nil {
			t.Fatalf("publish to the core role lane: %v", err)
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the core role publish: %v", err)
		}
		return received.Load() > 0
	})
	if client.SubOK() {
		t.Fatal("SubOK reports the durable bound while another connection holds it")
	}
}

// The reconnect hooks re-point state no subscription holds, the listener's interest, session and
// role stores among it, at the connection the bus now has. During the bind wait /v1 and the role
// lane already read those stores while the durable's restore is refused by design, so the hooks
// run once at each reconnect and on each replacement connection whatever that restore returned:
// gated on it, a replaced connection left every store on the closed one until the durable bound.
// Recovery keeps retrying the durable's restore, and does not run the hooks again for a connection
// they already moved to. The refused restore is a failure, so it stays an ERROR. The recovery's
// back-off between its attempts runs on the client's clock (WithClock), a fake the row moves past
// each back-off once the recovery has armed it.
func TestReconnectHooksRunWhileTheDurableCannotBind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reconnect func(*bus.Client) error
	}{
		{name: "in place", reconnect: func(client *bus.Client) error { return client.Conn.ForceReconnect() }},
		{name: "replaced connection", reconnect: func(client *bus.Client) error {
			client.Conn.Close()
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, uri := startNATS(t)
			clientLogs := captureBusLogs()
			start := time.Now()
			clock := clocktest.New(start)
			testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
			client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			waitOutHeldDurable(t, client, uri)
			hooked := make(chan *natsgo.Conn, 8)
			client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
				hooked <- conn
				return nil
			})
			logs := clientLogs.fromHere()
			if err := tc.reconnect(client); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			if conn := testwait.Receive(t, "the reconnect hook to run while the durable refuses the bind", hooked); conn != client.Conn {
				t.Fatal("the reconnect hook ran on a connection the client no longer has")
			}
			if client.SubOK() {
				t.Fatal("SubOK reports the durable bound while another connection holds it")
			}
			// Recovery retries the refused restore once its first back-off has passed on the
			// client's clock, and again once the next has: the row moves the clock to the end of
			// each once the recovery has armed it, the clock standing where the reconnect left it
			// until then. Each attempt asks rewatch for a run before it logs its failure, so once
			// the third attempt has logged, both retries have had their chance to run the hook
			// again. The retries after it, which go on while the durable is held, find what the
			// third found: the reconnect covered and no connection event since, so rewatch finds
			// the hooks not due and runs nothing.
			now := start
			for _, backOff := range recoveryBackOffs[:2] {
				now = now.Add(backOff)
				clock.AwaitArmedAt(t, fmt.Sprintf("the recovery's back-off ending %s after the reconnect", now.Sub(start)), now)
				clock.Set(now)
			}
			waitFor(t, "the recovery's third attempt at the refused restore", func() bool {
				return slices.Contains(logs.attempts("ERROR", "envoy nats recovery resubscribe failed"), 3)
			})
			if runs := len(hooked); runs != 0 {
				t.Fatalf("the reconnect hook ran %d more time(s) for one reconnect", runs)
			}
			if line := logs.lineAt("ERROR", "consumer is already bound"); !strings.Contains(line, "resubscribe failed") {
				t.Fatalf("the refused restore was not logged as a resubscribe failure at ERROR; first ERROR line: %q", logs.errorLine())
			}
		})
	}
}

// The reconnect hooks run one at a time, and a connection event that lands between runs gets a run
// of its own: a recovery that finds a run in progress waits for it, and starts no run for an event
// that run covered. Here a recovery waiting out a held durable runs them on the connection it
// dialed to replace a closed one, and an in-place reconnect of that connection right after the run
// ends runs them again, while the recovery's next attempt, once its back-off has passed, lands
// during the reconnect's run. Two events between runs, two runs, never two at once: a recovery that
// read the hooks as due while the reconnect's run was still in progress started a third, alongside
// it. Each run is held until the row releases it, and the recovery's back-off runs on the client's
// clock (WithClock), a fake the row moves past it while it holds the reconnect's run, so the
// recovery's next attempt comes during that run, and the row releases the run only once that
// attempt is waiting for it.
func TestReconnectHooksRunOneAtATimeOnceForEachEventBetweenRuns(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	clientLogs := captureBusLogs()
	start := time.Now()
	clock := clocktest.New(start)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	waitOutHeldDurable(t, client, uri)
	var runs, running, mostAtOnce atomic.Int32
	// entered receives the goroutine each run is made on as it begins, and the run then holds until
	// release lets it end; ended receives once it has.
	entered := make(chan uint64, 8)
	release := make(chan struct{}, 8)
	defer close(release)
	ended := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		runs.Add(1)
		now := running.Add(1)
		for most := mostAtOnce.Load(); now > most; most = mostAtOnce.Load() {
			if mostAtOnce.CompareAndSwap(most, now) {
				break
			}
		}
		entered <- goroutinetest.ID()
		<-release
		running.Add(-1)
		ended <- struct{}{}
		return nil
	})

	client.Conn.Close()
	// The recovery the close starts makes each of its attempts on the one goroutine, the run of the
	// hooks on the connection it dialed among them.
	recovery := testwait.Receive(t, "the hooks to run on the connection the recovery dialed", entered)
	release <- struct{}{}
	testwait.Receive(t, "the run on the connection the recovery dialed to end", ended)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the replacement in place: %v", err)
	}
	testwait.Receive(t, "the hooks to run for the in-place reconnect", entered)
	// The recovery's first attempt failed on the held durable and waits out its first back-off on
	// the client's clock. Its next attempt asks rewatch for a run, which waits for the reconnect's
	// run to end: the row holds that run until the attempt's goroutine is parked on rewatch's lock.
	backoff := start.Add(recoveryBackOffs[0])
	clock.AwaitArmedAt(t, "the recovery's back-off after its first attempt", backoff)
	clock.Set(backoff)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", recovery)
	testwait.Until(t, "the recovery's next attempt to wait in rewatch for the reconnect's run (the last read is its goroutine)", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, fmt.Sprintf("goroutine %d ", recovery)) {
				return trace, strings.HasPrefix(trace, header) && strings.Contains(trace, "/internal/bus.(*Client).rewatch(")
			}
		}
		return "the recovery's goroutine has returned", false
	})
	release <- struct{}{}
	testwait.Receive(t, "the reconnect's run to end", ended)
	// The recovery keeps retrying the refused restore, one attempt at a time, and each attempt asks
	// rewatch for a run before it logs its failure. An attempt that begins after the reconnect's run
	// has ended finds what every later attempt finds, both events covered and no event since, and the
	// attempt that came during the run has logged before it began. So once an attempt begun from here
	// has logged, every chance to run the hooks again has passed. That attempt begins once the
	// next back-off has passed on the client's clock.
	afterRun := clientLogs.fromHere()
	next := backoff.Add(recoveryBackOffs[1])
	clock.AwaitArmedAt(t, "the recovery's back-off after its attempt during the reconnect's run", next)
	clock.Set(next)
	waitFor(t, "a recovery attempt begun after the reconnect's run to log its refused restore", func() bool {
		begun := afterRun.attempts("INFO", "envoy nats recovery attempt")
		return len(begun) > 0 && slices.Contains(afterRun.attempts("ERROR", "envoy nats recovery resubscribe failed"), begun[0])
	})
	if got, most := runs.Load(), mostAtOnce.Load(); got != 2 || most != 1 {
		t.Fatalf("the hooks ran %d time(s) for two connection events between runs, at most %d at once; want 2 runs, one at a time", got, most)
	}
	if client.SubOK() {
		t.Fatal("SubOK reports the durable bound while another connection holds it")
	}
}

// A run of the reconnect hooks that fails is run again by a recovery, whatever restoring the
// subscriptions returned: an in-place reconnect that restored every subscription has no other
// reason to start one, so without it a failed run stayed failed, the state the hooks move left on
// what it last followed, until the next connection event. Here the hooks fail once after an
// in-place reconnect and run again with no other connection event.
func TestAFailedRunOfTheReconnectHooksRunsAgainWithoutAnotherConnectionEvent(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	type hookRun struct {
		conn      *natsgo.Conn
		goroutine uint64
	}
	ran := make(chan hookRun, 8)
	var runs atomic.Int32
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		ran <- hookRun{conn: conn, goroutine: goroutinetest.ID()}
		if runs.Add(1) == 1 {
			return errors.New("the first run fails")
		}
		return nil
	})

	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	var recoveryGoroutine uint64
	for run := 1; run <= 2; run++ {
		got := testwait.Receive(t, fmt.Sprintf("run %d of the reconnect hooks after an in-place reconnect whose first run failed", run), ran)
		if got.conn != client.Conn {
			t.Fatalf("run %d of the reconnect hooks was on a connection the client no longer has", run)
		}
		if run == 2 {
			recoveryGoroutine = got.goroutine
		}
	}
	if reconnects := client.Conn.Stats().Reconnects; reconnects != 1 {
		t.Fatalf("the connection reconnected %d time(s); want the one in-place reconnect, so no other connection event ran the hooks", reconnects)
	}
	// The run that succeeded covers the reconnect. It ran on the goroutine of the recovery the failed
	// run started, the one thing besides a connection event that runs the hooks, and that recovery
	// looks once more for hooks due after it clears its flag; once its goroutine has returned, every
	// chance to run them again has passed.
	waitFor(t, "the recovery that ran the hooks again to end", func() bool { return !goroutinetest.Live(recoveryGoroutine) })
	if extra := len(ran); extra != 0 {
		t.Fatalf("the reconnect hooks ran %d more time(s) after a run succeeded", extra)
	}
}

// A failure that wants a recovery while one is ending is not left to the next connection event:
// the caller finds the recovery's flag still set and starts none, so the recovery looks once more
// after it clears the flag. Here the connection a recovery dialed closes while that recovery's run
// of the hooks is finishing, a run that had made its requests and returns success: the closed
// connection's own recovery finds the first still running, and before the first looked again the
// client stayed on a closed connection for good. The row reads which goroutine handles each close
// (WithClosedHook), so it sees the closed connection's recovery return, having found the first
// still running, before it lets the first one end. The first one's run covers nothing, its
// connection gone, so it dials the replacement after its back-off, on the client's clock
// (WithClock), which the row moves past it.
func TestAConnectionThatClosesAsARecoveryEndsIsRecovered(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	closes := make(chan uint64, 4)
	clock := clocktest.New(time.Now())
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithClosedHook(func() { closes <- goroutinetest.ID() }), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	running := make(chan *natsgo.Conn, 1)
	finish := make(chan struct{})
	var runs atomic.Int32
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		if runs.Add(1) == 1 {
			running <- conn
			<-finish
		}
		return nil
	})

	client.Conn.Close()
	dialed := testwait.Receive(t, "the recovery to run the hooks on the connection it dialed", running)
	testwait.Receive(t, "the client's handling of the first connection's close", closes)
	dialed.Close()
	// The closed callback runs on the closed connection's callback goroutine, which nats.go ends
	// once that close's callbacks have returned, and starts its recovery on a goroutine of its own
	// (runEventWork). Once both have returned, that recovery has found the first still running and
	// left it to look again.
	callbacks := testwait.Receive(t, "the client's handling of the close of the connection the recovery dialed", closes)
	header := fmt.Sprintf("goroutine %d ", callbacks)
	started := fmt.Sprintf("created by %s in goroutine %d\n", bus.RunEventWorkName, callbacks)
	// One dump per ask: a goroutine that has returned never comes back, so both facts read off one
	// dump answer as they would off two.
	waitFor(t, "the closed connection's recovery to return, the first recovery still running", func() bool {
		return !slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
			return strings.HasPrefix(trace, header) || strings.Contains(trace, started)
		})
	})
	close(finish)
	waitForRecovery(t, clock, "the client to replace the connection that closed as the recovery ended", client.Connected)
	if client.Conn == dialed {
		t.Fatal("the client still holds the connection that closed")
	}
}

// While a bind's request is in flight, an in-place reconnect's restore and its run of the
// reconnect hooks do not wait for it. A reconnect can lose that request, which JetStream then waits
// out for 10 s, and a listener's bind attempts run every 2 s through its bind wait; a restore that
// waited for the bind left the stores /v1 and the role lane read on the old watchers for those 10 s.
// The registration that bind leaves is not lost and not bound twice: the recovery the reconnect
// starts binds it once the bind in flight has failed, and a message reaches its handler once. A
// registration left to its bind in flight is the design working, not a failure, so nothing on the
// way logs an ERROR.
//
// The relay swallows the bind's consumer lookup, and a recorder in front of it keeps what the
// client sent, the lookup's reply subject among it. nats.go keeps the lookup waiting across the
// reconnect in place, its reply subscription sent again on the new link, so once the hooks have
// run, the fact the row tests, the row answers the lookup as a server that could not serve it
// would, and the bind returns that error at once rather than at the end of its wait; a restore
// that waited for the bind would have run the hooks only after that. Every request of the client
// waits to the test's give-up (bus.Answered), since the row needs the others answered and answers
// the lost lookup itself. nats.go waits shortReconnectWait, not the bus's second, before it
// redials in place (WithReconnectWait): the row waits for the reconnect and reads no duration. The
// recovery's back-off runs on the client's clock (WithClock), a fake the row moves past it once it
// is armed.
func TestAnInPlaceReconnectDoesNotWaitForABindInFlight(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	proxy := startRelayProxy(t, uri)
	sent := startSentRecorder(t, proxy.url())
	clientLogs := captureBusLogs()
	clock := clocktest.New(time.Now())
	client, err := bus.Connect([]string{sent.url()}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	const consumer = "bind-in-flight"
	deliverSubject := natsgo.NewInbox()
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: deliverSubject,
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}); err != nil {
		t.Fatalf("add the durable: %v", err)
	}
	// Each run of the hooks reports whether the bind in flight had returned by the time it ran.
	var bindReturned atomic.Bool
	hooked := make(chan bool, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- bindReturned.Load()
		return nil
	})
	const subject, markerSubject = "notifications.github.test.bind-in-flight", "notifications.github.test.bind-in-flight-marker"
	var delivered, markers atomic.Int32
	bound := make(chan error, 1)

	logs := clientLogs.fromHere()
	proxy.arm("$JS.API.CONSUMER.INFO.")
	go func() {
		_, err := client.Subscribe("", func(msg *natsgo.Msg) {
			if msg.Subject == markerSubject {
				markers.Add(1)
			} else {
				delivered.Add(1)
			}
			_ = msg.Ack()
		}, natsgo.Bind(bus.Stream, consumer), natsgo.ManualAck())
		bindReturned.Store(true)
		bound <- err
	}()
	waitFor(t, "the bind's consumer lookup to reach the link", func() bool {
		failIfReturned(t, "the bind", "its consumer lookup reached the link", bound)
		select {
		case <-proxy.swallowed:
			return true
		default:
			return false
		}
	})
	// The durable's create looked it up before the bind did, so the bind's lookup is the last.
	reply := sent.lastReplyTo(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer)
	proxy.drop()

	// Nothing but the row's answer below, or the lookup's wait at the test's give-up, ends the bind.
	if returned := testwait.Receive(t, "the reconnect hooks to run", hooked); returned {
		t.Fatalf("the reconnect hooks ran once the bind in flight had given up (%v); want them run while it was still in flight", testwait.Receive(t, "the bind's error", bound))
	}
	// The answer reaches the client once the server holds the reply subscription the reconnect sent
	// again, so the row sends it at each ask until the bind has returned; nats.go takes the first
	// that arrives, and drops the rest.
	admin := testnats.Connect(t, uri)
	unserved := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	err = testwait.Until(t, "the bind whose lookup was lost to return once the lookup is answered", func() (error, bool) {
		select {
		case err := <-bound:
			return err, true
		default:
		}
		if err := admin.Publish(reply, unserved); err != nil {
			t.Fatalf("answer the lost lookup: %v", err)
		}
		return nil, false
	})
	if err == nil {
		t.Fatal("the bind whose lookup the link lost succeeded, so nothing was in flight across the reconnect")
	}

	// The recovery's attempt that found the bind in flight waits out its back-off, a second on the
	// client's clock, and the next one binds the registration; one that began after the bind failed
	// has bound it already.
	waitForRecovery(t, clock, "the recovery to bind the registration the lost bind left", client.SubOK)
	data, _ := json.Marshal(map[string]string{"test": "bind-in-flight"})
	if _, err := client.JS().Publish(subject, data); err != nil {
		t.Fatalf("publish: %v", err)
	}
	waitFor(t, "the message to reach the bound registration", func() bool { return delivered.Load() >= 1 })
	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(markerSubject, data)
		return err
	}, &markers)
	if count := delivered.Load(); count != 1 {
		t.Fatalf("the message reached the handler %d times; want once, from one binding", count)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a reconnect that left a registration to its bind in flight logged an error: %s", line)
	}
	if line := logs.lineAt("INFO", "envoy nats resubscribe left to the bind in flight"); line == "" {
		t.Fatal("the restore never logged the registration it left to the bind in flight")
	}
}

// sentRecorder relays each connection it takes to the address a URL names and keeps everything its
// clients send, so a test reads a request a relay behind it swallowed (relayProxy.arm), the reply
// subject the request's answer goes to among it. A connection that the far side ends ends the
// client's too, so a drop behind it (relayProxy.drop) reaches the client, whose reconnect comes back
// through it.
type sentRecorder struct {
	listener net.Listener
	target   string
	relayed  string

	mu   sync.Mutex
	sent []byte
}

// startSentRecorder relays to the server uri names, from a loopback address of its own
// (testport.LoopbackIP). Its url is uri pointed at the recorder.
func startSentRecorder(t *testing.T, uri string) *sentRecorder {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %q: %v", uri, err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	if err != nil {
		t.Fatalf("recorder listen: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &sentRecorder{listener: listener, target: server.Host, relayed: relayed.String()}
	t.Cleanup(func() { _ = listener.Close() })
	go r.serve()
	return r
}

func (r *sentRecorder) url() string { return r.relayed }

func (r *sentRecorder) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *sentRecorder) relay(client net.Conn) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := client.Read(buf)
		if n > 0 {
			r.mu.Lock()
			r.sent = append(r.sent, buf[:n]...)
			r.mu.Unlock()
			if _, err := server.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// lastReplyTo is the reply subject of the last request a client sent on subject so far, read from
// the protocol line that sent it ("PUB <subject> <reply> <size>", or HPUB's with headers).
func (r *sentRecorder) lastReplyTo(t *testing.T, subject string) string {
	t.Helper()
	r.mu.Lock()
	sent := string(r.sent)
	r.mu.Unlock()
	prefix := "PUB " + subject + " "
	at := strings.LastIndex(sent, prefix)
	if at < 0 {
		t.Fatalf("no client sent a request on %s through the recorder", subject)
	}
	line := sent[at+len(prefix):]
	line, _, _ = strings.Cut(line, "\r\n")
	fields := strings.Fields(line)
	if len(fields) < 2 {
		t.Fatalf("the request on %s names no reply subject: %q", subject, line)
	}
	return fields[0]
}

// waitOutHeldDurable puts client where a listener waiting out the task that holds its durable is:
// a durable bound from another connection on uri, and client's own bind of it refused, which
// leaves its JetStream subscription registered but unbound.
func waitOutHeldDurable(t *testing.T, client *bus.Client, uri string) {
	t.Helper()
	const consumer = "held-elsewhere"
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: natsgo.NewInbox(),
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}); err != nil {
		t.Fatalf("add the durable: %v", err)
	}
	holderConn := testnats.Connect(t, uri)
	t.Cleanup(holderConn.Close)
	holderJS, err := holderConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("holder JetStream: %v", err)
	}
	if _, err := holderJS.Subscribe("", func(msg *natsgo.Msg) { _ = msg.Ack() }, natsgo.Bind(bus.Stream, consumer), natsgo.ManualAck()); err != nil {
		t.Fatalf("bind the durable as the other task: %v", err)
	}
	// The holder's bind returns before the server has read its SUB, and a Flush proves only that it
	// has: nats-server applies the new interest on the consumer's own goroutine afterwards
	// (updateDeliveryInterest), so until the consumer reports itself push-bound, the consumer info a
	// second bind reads says it is free, and that bind succeeds.
	waitFor(t, "the durable to be push-bound to the other task", func() bool {
		info, err := holderJS.ConsumerInfo(bus.Stream, consumer)
		return err == nil && info.PushBound
	})
	_, err = client.Subscribe("", func(msg *natsgo.Msg) { _ = msg.Ack() }, natsgo.Bind(bus.Stream, consumer), natsgo.ManualAck())
	if err == nil {
		t.Fatal("bound a durable another connection holds")
	}
	if !strings.Contains(err.Error(), "consumer is already bound") {
		t.Fatalf("the bind of a durable another connection holds failed for another reason: %v", err)
	}
}

func TestCoreSubscriptionsShareQueueGroup(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	first, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect first client: %v", err)
	}
	defer first.Close()
	second, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect second client: %v", err)
	}
	defer second.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()

	var received atomic.Int32
	handler := func(*natsgo.Msg) { received.Add(1) }
	const subject = "notifications.role.queue-group"
	const queue = "envoy-listener-test-machine"
	if _, err := first.SubscribeCore(subject, handler, queue); err != nil {
		t.Fatalf("subscribe first core role lane: %v", err)
	}
	if _, err := second.SubscribeCore(subject, handler, queue); err != nil {
		t.Fatalf("subscribe second core role lane: %v", err)
	}
	// A SUB is asynchronous on the wire: flush the subscribing connections, not
	// the publisher's, so the server holds both queue members before the first
	// publish. Core NATS drops a message with no subscriber.
	for name, client := range map[string]*bus.Client{"first": first, "second": second} {
		if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush %s subscription: %v", name, err)
		}
	}
	for range 3 {
		if err := publisher.Publish(subject, []byte("queued")); err != nil {
			t.Fatalf("publish queue test message: %v", err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush queue test messages: %v", err)
	}
	waitFor(t, "one queue delivery per role event", func() bool {
		return received.Load() == 3
	})
}

// TestSubOK_AfterSubscribe verifies SubOK is true after subscribing.
func TestSubOK_AfterSubscribe(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	_, err = subscribeAllNotifications(client, func(msg *natsgo.Msg) {
		_ = msg.Ack()
	}, natsgo.DeliverNew(), natsgo.AckExplicit(), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	if !client.SubOK() {
		t.Fatal("SubOK should be true after Subscribe")
	}
}

// TestRecovery_ClosedTriggersWithoutPublish verifies that when the NATS
// connection enters CLOSED state (without any Publish call), the ClosedCB
// triggers recovery and the subscription is restored. After recovery,
// messages flow normally through the restored subscription.
func TestRecovery_ClosedTriggersWithoutPublish(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	var received atomic.Int32
	_, err = subscribeAllNotifications(client, func(msg *natsgo.Msg) {
		received.Add(1)
		_ = msg.Ack()
	}, natsgo.Durable("recovery-test"), natsgo.DeliverNew(), natsgo.AckExplicit(), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	if !client.SubOK() {
		t.Fatal("SubOK should be true before disconnect")
	}

	// Force CLOSED state by closing the underlying connection directly.
	// This triggers ClosedCB → onClosed → go recover().
	// Note: we call Conn.Close() on the underlying nats.Conn, NOT client.Close()
	// which would also close stopCh and prevent recovery.
	client.Conn.Close()

	// Wait for recovery to complete (recover creates new connection + resubscribes).
	waitFor(t, "SubOK to become true after recovery", client.SubOK)

	// Publish a message through the recovered connection and verify delivery.
	// This proves the subscription is functional after recovery — no Publish call
	// was needed to trigger recovery (the ClosedCB did it).
	data, _ := json.Marshal(map[string]string{"test": "recovery"})
	_, err = client.JS().Publish("notifications.github.test.recovery", data)
	if err != nil {
		t.Fatalf("publish after recovery: %v", err)
	}

	waitFor(t, "message delivered after recovery", func() bool {
		return received.Load() >= 1
	})
}

// TestRecovery_AtMostOneSubscription verifies that after recovery, only one
// subscription callback is active (no duplicate message delivery). The server holds one
// subscription on the durable's deliver subject, and a marker published after the message reaches
// the handler after it, so the message's count is final once the marker is in. A close that lands
// while a recovery still runs the hooks makes it back off, on the client's clock (WithClock), which
// the row moves past each back-off.
func TestRecovery_AtMostOneSubscription(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	clock := clocktest.New(time.Now())
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	const marker = "notifications.github.test.dedup-marker"
	var received, markers atomic.Int32
	_, err = subscribeAllNotifications(client, func(msg *natsgo.Msg) {
		if msg.Subject == marker {
			markers.Add(1)
		} else {
			received.Add(1)
		}
		_ = msg.Ack()
	}, natsgo.Durable("dedup-sub-test"), natsgo.DeliverNew(), natsgo.AckExplicit(), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	deliverSubject := deliverSubjectOf(t, client, "dedup-sub-test")

	// Trigger recovery by closing the underlying connection.
	client.Conn.Close()
	waitForRecovery(t, clock, "first recovery", client.SubOK)

	// Trigger recovery again.
	client.Conn.Close()
	waitForRecovery(t, clock, "second recovery", client.SubOK)

	// Reset counter and publish a single message.
	received.Store(0)
	data, _ := json.Marshal(map[string]string{"test": "dedup"})
	_, err = client.JS().Publish("notifications.github.test.dedup", data)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	// Wait for delivery.
	waitFor(t, "message delivered", func() bool {
		return received.Load() >= 1
	})

	// A duplicate delivery from a stale subscription would come before the marker.
	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(marker, data)
		return err
	}, &markers)
	if count := received.Load(); count != 1 {
		t.Fatalf("expected exactly 1 delivery (at-most-one subscription), got %d", count)
	}
}

// TestRecovery_ConcurrentRecoverySerializes verifies that multiple concurrent
// calls to recovery (e.g., ClosedCB firing while recovery is already running)
// do not spawn competing retry goroutines. The atomic recovering flag ensures
// at most one recovery goroutine runs at a time. The server holds one subscription on the
// durable's deliver subject, and a marker published after the message reaches the handler after
// it, so the message's count is final once the marker is in. A close that lands while a recovery
// still runs the hooks makes it back off, on the client's clock (WithClock), which the row moves
// past each back-off.
func TestRecovery_ConcurrentRecoverySerializes(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	clock := clocktest.New(time.Now())
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	const marker = "notifications.github.test.concurrent-marker"
	var received, markers atomic.Int32
	_, err = subscribeAllNotifications(client, func(msg *natsgo.Msg) {
		if msg.Subject == marker {
			markers.Add(1)
		} else {
			received.Add(1)
		}
		_ = msg.Ack()
	}, natsgo.Durable("concurrent-test"), natsgo.DeliverNew(), natsgo.AckExplicit(), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	deliverSubject := deliverSubjectOf(t, client, "concurrent-test")

	// Trigger multiple recovery cycles in rapid succession. Each cycle closes
	// the connection, waits for recovery, then immediately triggers another.
	// This verifies recovery is resilient to repeated CLOSED transitions and
	// doesn't accumulate stale subscriptions or leak goroutines.
	for range 3 {
		client.Conn.Close()
		waitForRecovery(t, clock, "recovery between rapid closes", client.SubOK)
	}

	// After all recovery cycles, publish and verify single delivery.
	received.Store(0)
	data, _ := json.Marshal(map[string]string{"test": "concurrent"})
	_, err = client.JS().Publish("notifications.github.test.concurrent", data)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	waitFor(t, "delivery after recovery cycles", func() bool {
		return received.Load() >= 1
	})
	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(marker, data)
		return err
	}, &markers)
	if count := received.Load(); count != 1 {
		t.Fatalf("expected exactly 1 delivery after recovery cycles, got %d", count)
	}
}

func TestStreamSubjectsIncludesDispatchEvents(t *testing.T) {
	t.Parallel()
	for _, subject := range bus.StreamSubjects() {
		if subject == "notifications.dispatch.>" {
			return
		}
	}
	t.Fatal("dispatch notification subject is not retained by the stream")
}

func TestConnectedReportsLiveConnection(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	if !client.Connected() {
		t.Fatal("connected client reported unhealthy")
	}
}

func TestReconnectHookRunsAfterReconnect(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	hookRan := make(chan *natsgo.Conn, 1)
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		hookRan <- conn
		return nil
	})
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	if conn := testwait.Receive(t, "the reconnect hook to run", hookRan); conn != client.Conn {
		t.Fatal("reconnect hook received a stale connection")
	}
}

// A lost connection runs the disconnect hooks before the reconnect hooks of the reconnect that
// follows: a KV watcher's subscription survives the outage, so the hook is what tells its cache it
// stopped following the bucket, and the reconnect hook's read starts after that.
func TestDisconnectHookRunsBeforeTheReconnectHook(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	events := make(chan string, 4)
	client.AddDisconnectHook(func() { events <- "disconnected" })
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		events <- "reconnected"
		return nil
	})
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	for _, want := range []string{"disconnected", "reconnected"} {
		if got := testwait.Receive(t, "the "+want+" hook to run", events); got != want {
			t.Fatalf("hook ran %q, want %q next", got, want)
		}
	}
}

func TestJetStreamPublishDeduplicatesAStableEnvelopeDestination(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	item := contracts.Envelope{
		EventID:        "dispatch-42",
		Source:         "dispatch",
		SourceEventID:  "42",
		Topic:          "notifications.dispatch.issue.TEST-1.ask.answered",
		DedupeKey:      "dispatch-42",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "TEST-1 ask answered",
		TraceID:        "dispatch-42",
	}
	if err := client.Publish(item); err != nil {
		t.Fatalf("first publish: %v", err)
	}
	if err := client.Publish(item); err != nil {
		t.Fatalf("retry publish: %v", err)
	}

	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("retained messages = %d, want one after a retry with the same destination", info.State.Msgs)
	}
}

// A Go Legion daemon of an earlier release publishes its controller notices on
// notifications.legion.<project>.controller, one name of the notifications.legion.<project>.<name>
// family, through the listener's publish route; a current daemon publishes them to the
// controller's role topic, and its workflow notices to each architect's. That route publishes to
// JetStream, so the stream must carry the subject; outside every stream subject JetStream has no
// responder and the route answers 500.
// The retained copy is not a replay for a pane: a pane subscribes over core NATS and gets only what
// is published while it is subscribed.
func TestJetStreamPublishRetainsLegionIssueNotices(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	item := contracts.Envelope{
		EventID:        "notice-42",
		Source:         "agent",
		SourceEventID:  "notice-42",
		Topic:          "notifications.legion.omp.LEGION-208",
		DedupeKey:      "legion-outbox:42",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "pr-blocked on LEGION-208",
		TraceID:        "notice-42",
	}
	if err := client.Publish(item); err != nil {
		t.Fatalf("publish Legion notice: %v", err)
	}
	retained, err := client.JS().GetLastMsg(bus.Stream, item.Topic)
	if err != nil {
		t.Fatalf("read retained Legion notice: %v", err)
	}
	var got contracts.Envelope
	if err := json.Unmarshal(retained.Data, &got); err != nil {
		t.Fatalf("decode retained Legion notice: %v", err)
	}
	if got.EventID != item.EventID {
		t.Fatalf("retained notice event = %q, want %q", got.EventID, item.EventID)
	}
}

// A closed connection is replaced once, however many callers find it closed at once: the recovery
// its ClosedCB starts and a publish each dial a replacement, and the one that installs second
// closes its own and uses the first's. Otherwise the first is orphaned, still connected, and Close
// leaves it running; with MaxReconnect -1 it then reconnects forever once its server is gone. The
// server's own count of client connections (its monitoring endpoint, /connz) shows it. The publish
// that races the recovery arrives once: the connection the second dialler closes carries nothing,
// since ensureConnWithContext never hands it to its caller. An observer of its own counts it.
//
// The discarded connection closes without its callbacks. Its ClosedCB would log a second
// `envoy nats connection closed` and start a recovery, and its DisconnectedErrCB would log a second
// `envoy nats disconnected`, so each round's close logs each of those once and starts one
// recovery. Not every close races (the publish can find the recovery's connection already
// installed), so the test closes again until one does, and the discard's own line shows it did.
//
// It runs directly and through a SOCKS5 proxy (ENVOY_NATS_SOCKS5_PROXY). Through the proxy, every
// connection goes through it: the first, and at least the two the raced close dials, each handed
// the server's address as the URL spells it. Each client reads an environment of its own
// (WithEnvironment), one that names nothing directly, whatever the shell running the test set.
func TestAClosedConnectionIsReplacedOnceAndCloseLeavesNoneOpen(t *testing.T) {
	// Not parallel: its rows read every goroutine of the process (callbackDispatchersIdle).
	t.Run("direct", func(t *testing.T) {
		closedConnectionIsReplacedOnce(t, nil)
	})
	t.Run("through a SOCKS5 proxy", func(t *testing.T) {
		var proxy *testsocks5.Server
		var server string
		closedConnectionIsReplacedOnce(t, func(uri string) []bus.ConnectOption {
			server = hostOf(t, uri)
			proxy = testsocks5.Start(t, server)
			return []bus.ConnectOption{bus.WithEnvironment(proxied(proxy.Addr))}
		})
		requests := proxy.Requests()
		if len(requests) < 3 {
			t.Fatalf("the proxy received %d requests, want the first connection's and the two the raced close dialled", len(requests))
		}
		for _, request := range requests {
			if request.Address != server {
				t.Fatalf("the proxy received %+v, want every request for %s", requests, server)
			}
		}
	})
}

// closedConnectionIsReplacedOnce is TestAClosedConnectionIsReplacedOnceAndCloseLeavesNoneOpen's
// body; through, when not nil, gives the client's connect options for the server at uri, its
// environment among them, and when nil the client reads an environment that names nothing.
func closedConnectionIsReplacedOnce(t *testing.T, through func(uri string) []bus.ConnectOption) {
	srv, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	const name = "replaced-once"
	byName := serverConnections(t, srv)
	// connections is how many connections the server holds under the client's name, which nats.go
	// sends in its CONNECT, so the observer's own connection is not counted.
	connections := func() int {
		t.Helper()
		return len(byName()[name])
	}
	// settle waits for the server to hold want of the client's connections, bounded only by the test
	// binary's deadline (testwait.Until), and fails with the count it last read.
	settle := func(want int, when string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d connection(s) open %s", want, when), func() (int, bool) {
			open := connections()
			return open, open == want
		})
	}

	logs := captureBusLogs()
	options := bus.Answered(t, bus.WithName(name), bus.WithLogger(logs.logger))
	if through != nil {
		options = append(options, through(uri)...)
	} else {
		options = append(options, bus.WithEnvironment(lookupOf(nil)))
	}
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, options...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	var mu sync.Mutex
	arrived := map[string]int{}
	if _, err := observer.Subscribe("notifications.github.acme.widgets.push.branch.main", func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil {
			mu.Lock()
			arrived[item.DedupeKey]++
			mu.Unlock()
		}
	}); err != nil {
		t.Fatalf("observer subscribe: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("observer flush: %v", err)
	}
	arrivals := func(key string) int {
		mu.Lock()
		defer mu.Unlock()
		return arrived[key]
	}
	publishOnce(t, client, "before-the-close")

	const maxRounds = 5
	rounds := 0
	for logs.count(name, "envoy nats discarded a second replacement connection") == 0 {
		if rounds == maxRounds {
			t.Fatalf("in %d closes the publish never raced the recovery to replace the connection", maxRounds)
		}
		rounds++
		key := fmt.Sprintf("after-close-%d", rounds)
		client.Conn.Close()
		publishOnce(t, client, key)
		waitFor(t, "the publish after the close to reach the observer", func() bool { return arrivals(key) > 0 })
		// The close's recovery ends once it has a connection it serves with, the one it dialled or
		// the publish's, and has run the hooks on it; a replacement it dialled second it has
		// discarded by then, and said so.
		waitFor(t, fmt.Sprintf("the recovery close %d started to end", rounds), func() bool {
			return logs.count(name, "envoy nats recovery successful") == rounds
		})
		// A second copy would come on another connection of the client's. The server reads a
		// connection to its end before it drops it, and delivers what it read to the observer ahead
		// of its answer to the observer's next round trip: once the server holds the client's one
		// connection and that round trip has returned, a second copy has arrived.
		settle(1, "once the publish and the recovery have replaced the closed one")
		if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("observer flush: %v", err)
		}
		if got := arrivals(key); got != 1 {
			t.Fatalf("the publish after close %d arrived %d times, want 1", rounds, got)
		}
	}
	t.Logf("close %d raced: the publish and the recovery each replaced the closed connection", rounds)
	// The discarded connection's callbacks, had its close queued any, would run on its own
	// dispatcher, which runs every callback its connection's close queued and then returns: once
	// every dispatcher in the process waits for a callback, every line they logged is in.
	waitFor(t, "every nats.go callback dispatcher to have run what it was handed", callbackDispatchersIdle)
	for _, msg := range []string{"envoy nats connection closed", "envoy nats disconnected", "envoy nats recovery attempt"} {
		if got := logs.count(name, msg); got != rounds {
			t.Errorf("%d %q records after %d close(s), want one each: the discarded connection's callbacks ran", got, msg, rounds)
		}
	}
	if got := logs.count(name, "envoy nats recovery: already healthy"); got != 0 {
		t.Errorf("%d %q records, want none: the discarded connection's close started a recovery", got, "envoy nats recovery: already healthy")
	}

	observer.Close()
	client.Close()
	settle(0, "after Close")
}

// A start the server refuses returns no client, so no caller can Close what it dialled: the
// constructor closes that connection itself, and the recovery the close begins (onClosed) finds the
// client stopped and dials nothing. A replacement it dialled would be held by no one, connected
// until its server went and then, with MaxReconnect -1, reconnecting for the rest of the process,
// logging `envoy nats reconnect attempt failed` once a minute into whatever then holds the default
// logger: TestAStuckDeliveryStillEndsTheKVWatchers once failed on the ones refused starts left. A
// server that holds no notification stream fails the start check (StreamPresent). The server lists a connection the client closed until its read loop
// sees the close, so the test polls its connection list rather than reading it once: on main the
// replacement stays listed for good, and the poll runs out.
func TestARefusedStartLeavesNoConnectionOpen(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	connections := serverConnections(t, srv)
	logs := captureBusLogs()
	const name = "refused-start"
	check := bus.WithStartCheck(func(client *bus.Client) error { return bus.StreamPresent(client, clock.Real(), bus.RequestTimeout) })
	client, err := bus.Connect([]string{uri}, bus.Answered(t, check, bus.WithName(name), bus.WithLogger(logs.logger))...)
	if err == nil {
		client.Close()
		t.Fatal("a start on a server that holds no stream started")
	}
	// The recovery ends at once either way: cancelled, or successful once it has installed the
	// replacement it dialled.
	waitFor(t, "the recovery the refused start's close began to end", func() bool {
		return logs.count(name, "envoy nats recovery cancelled") > 0 || logs.count(name, "envoy nats recovery successful") > 0
	})
	if got := logs.count(name, "envoy nats recovery attempt"); got != 0 {
		t.Errorf("the recovery the refused start's close began made %d attempt(s), want none", got)
	}
	testwait.Until(t, "the server to hold no connection of the refused start (the last read is the ones it held)", func() ([]uint64, bool) {
		open := connections()[name]
		return open, len(open) == 0
	})
}
