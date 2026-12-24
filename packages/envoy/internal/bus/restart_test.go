package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// shortReconnectWait is the wait nats.go makes between two rounds of a client's reconnect attempts,
// in place of the bus's second (WithReconnectWait), in the tests of package bus_test that need a
// reconnect, in place or after a restart: each waits for the reconnect it needs and never reads how
// long it took.
const shortReconnectWait = 20 * time.Millisecond

// The listener opens its interest registry, session registry and CI store from client.Conn once,
// at start. A NATS server restart must leave that state working: the connection reconnects in
// place rather than closing, so a JetStream handle taken from it before the restart is still bound
// to a live connection afterwards.
func TestAServerRestartKeepsJetStreamStateTakenFromTheConnection(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "server-restart"})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}

	srv.Stop(t)
	srv.Start(t)
	// The reconnect, not a status read: a client that has yet to read the restart's disconnect still
	// reports itself connected, and a put sent then waits out its whole request wait unanswered.
	waitFor(t, "the client to reconnect", func() bool { return client.Conn.Stats().Reconnects > 0 && client.Connected() })
	testwait.Until(t, "a KV handle taken before the restart to put once the client reconnected (the last read is the put's error)", func() (string, bool) {
		_, err := kv.Put("key", []byte("value"))
		return fmt.Sprint(err), err == nil
	})
}

// A publish while the server is away fails, and a publish that failed is never sent later: the
// callers treat an error as not delivered (a role-lane forward as delivery_failed, a webhook as a
// 500 for the sender to retry), so a copy held and sent after reconnecting would arrive twice. The
// publish waits for the reconnect until its bound, publishBound on the client's clock (WithClock),
// which the row moves to the bound. nats.go marks the connection CONNECTED before the client's
// reconnect callback and reconnect work (onReconnect, afterReconnect) run, so the row registers a
// reconnect hook (AddReconnectHook), then once the client has noticed the server is gone (while
// the relay still refuses reconnects) reads HookedConnectionEvents and empties the hook channel,
// and after letting the reconnect through waits for both the hook to run and HookedConnectionEvents
// to rise past that reading before publishing its marker. That ensures both signals come from the
// reconnect after the outage and afterReconnect (restore, then the hooks) has run to completion
// first, putting the marker after any copy either nats.go or the client's reconnect work could
// send, so the observer's first message is the marker. The client reaches the server through a
// relay that refuses its reconnects until the observer holds its subscription, so neither the
// reconnect nor its work can send a held copy before the observer is there to see it.
func TestAPublishThatFailedWhileReconnectingIsNeverSent(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	proxy := startRelayProxy(t, uri)
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.Connect([]string{proxy.url()}, bus.Answered(t, bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	reconnected := make(chan struct{}, 4)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		reconnected <- struct{}{}
		return nil
	})

	proxy.refuse.Store(true)
	srv.Stop(t)
	waitFor(t, "the client to notice the server is gone", func() bool { return !client.Connected() })
	hookedBefore := client.HookedConnectionEvents()
	for draining := true; draining; {
		select {
		case <-reconnected:
		default:
			draining = false
		}
	}
	item := contracts.Envelope{
		EventID:       "evt-publish-while-reconnecting",
		Source:        "agent",
		SourceEventID: "source-publish-while-reconnecting",
		Topic:         "notifications.role.publish-while-reconnecting",
		DedupeKey:     "publish-while-reconnecting",
		IssuedAt:      contracts.NowMillis(),
	}
	published := make(chan error, 1)
	go func() { published <- client.Publish(item) }()
	// Publish arms its bound as it begins, and the core publish under it arms its own
	// (PublishCoreContext), so two are due then.
	deadline := start.Add(bus.PublishBound)
	clock.AwaitArmedCountAt(t, "the publish's bounds", deadline, 2)
	clock.Set(deadline)
	if err := testwait.Receive(t, "the publish while the server was away to end at its bound", published); err == nil {
		t.Fatal("a core publish while the server was away reported success")
	}

	srv.Start(t)
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	received := make(chan *natsgo.Msg, 4)
	if _, err := observer.ChanSubscribe(item.Topic, received); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush subscription: %v", err)
	}
	proxy.refuse.Store(false)
	testwait.Receive(t, "the reconnect hook to run after the server came back", reconnected)
	waitFor(t, "the client's reconnect work to finish", func() bool {
		return client.HookedConnectionEvents() > hookedBefore
	})
	if err := client.Conn.Publish(item.Topic, []byte("marker")); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the marker: %v", err)
	}
	if message := testwait.Receive(t, "the marker published after the reconnect", received); string(message.Data) != "marker" {
		t.Fatalf("the publish that failed was sent after the reconnect: %s", message.Data)
	}
}

// A publish while the connection is reconnecting waits for the reconnect, within its own deadline,
// rather than failing at once: a webhook that gets an error answers 503, and the sender does not
// redeliver, so a failure fast enough to beat a one-second NATS restart loses the event. The
// server starts again only once the publish is inside its wait for the reconnect, which reports
// each pass (WithReconnectWaitTick), and the publish's bounds run on the client's clock (WithClock,
// and WithPublishAcknowledgementClock for the stored publish's own), which stands still: the
// publish succeeds while its deadline is still ahead.
func TestAPublishWhileReconnectingWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clock := clocktest.New(time.Now())
	waiting := make(chan struct{}, 1)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t,
		bus.WithClock(clock), bus.WithPublishAcknowledgementClock(clock), bus.WithReconnectWait(shortReconnectWait),
		bus.WithReconnectWaitTick(func() {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	srv.Stop(t)
	waitFor(t, "the client to start reconnecting", func() bool { return client.Conn.IsReconnecting() })
	item := contracts.Envelope{
		EventID:        "evt-publish-across-restart",
		Source:         "github",
		SourceEventID:  "source-publish-across-restart",
		Topic:          "notifications.github.acme.widgets.push.branch.main",
		DedupeKey:      "publish-across-restart",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "publish across a NATS restart",
		TraceID:        "trace-publish-across-restart",
	}
	published := make(chan error, 1)
	go func() { published <- client.Publish(item) }()
	testwait.Receive(t, "the publish to wait for the reconnect", waiting)
	srv.Start(t)
	if err := testwait.Receive(t, "the publish to end once the server is back", published); err != nil {
		t.Fatalf("a JetStream publish during a NATS restart failed: %v", err)
	}
}

// A connection that reconnects while Drain is still draining belongs to a process that is shutting
// down: the reconnect closes it, quietly, instead of re-subscribing or logging a failure. The
// delivery is held in its handler until the row ends, which keeps the drain draining, and the
// drain's deadline and its deliveries' share of it run on the client's clock (WithClock), which
// stands still, so only the reconnect can end the drain.
func TestAReconnectDuringDrainClosesQuietly(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clientLogs := captureBusLogs()
	clock := clocktest.New(time.Now())
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	subscription, err := client.SubscribeCore("notifications.role.reconnect-during-drain", func(*natsgo.Msg) {
		started <- struct{}{}
		<-release
	}, "reconnect-during-drain")
	if err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	if err := client.Conn.Publish("notifications.role.reconnect-during-drain", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the delivery to reach its handler", started)

	logs := clientLogs.fromHere()
	// The drain drains the delivery's subscription once it is past its check of a reconnecting
	// connection, so the subscription's draining status says the drain has got there.
	draining := subscription.StatusChanged(natsgo.SubscriptionDraining)
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(15 * time.Second) }()
	testwait.Receive(t, "the drain to drain the delivery's subscription", draining)
	srv.Stop(t)
	srv.Start(t)
	// Drain returns context.DeadlineExceeded once its deliveries' share of the 15 s runs out, at
	// 12 s (the 3 s drainHookReserve kept for the hooks), or its own deadline passes, so its own
	// answer says whether the reconnect ended it first; neither passes on the client's clock.
	if err := testwait.Receive(t, "the drain to end", drained); errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the reconnect during the drain did not end it before its deadline: %v", err)
	}
	if !client.Conn.IsClosed() {
		t.Fatal("the drain ended with the reconnected connection still open")
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a reconnect during the drain logged an error: %s", line)
	}
}

// busLogs reads the JSON records a logger of one test's own writes (captureBusLogs): every record
// since the logger was made, or, for a reader fromHere returned, since that call.
type busLogs struct {
	written *logtest.Buffer
	from    int
	// logger writes the records. The test gives it to each client whose lines it reads
	// (bus.WithLogger), so it reads its own clients' lines alone and can run in parallel with the
	// package's other tests.
	logger *slog.Logger
}

// String is every record logged since the reader's start, one per line.
func (l *busLogs) String() string {
	return l.written.String()[l.from:]
}

// fromHere is a reader of the records l's logger writes from now on, for a test that reads what
// its clients log after a step it takes once they are connected. slog's JSON handler writes each
// record in one Write, so the reader starts at the start of a record.
func (l *busLogs) fromHere() *busLogs {
	return &busLogs{written: l.written, from: l.written.Len(), logger: l.logger}
}

func (l *busLogs) errorLine() string {
	return l.lineAt("ERROR", "")
}

// lines returns the records logged so far, one per line.
func (l *busLogs) lines() []string {
	return strings.Split(l.String(), "\n")
}

// lineAt returns the first record at level whose text holds fragment, or "".
func (l *busLogs) lineAt(level, fragment string) string {
	for _, line := range l.lines() {
		if strings.Contains(line, `"level":"`+level+`"`) && strings.Contains(line, fragment) {
			return line
		}
	}
	return ""
}

// attempts decodes, in the order they were logged, the attempt numbers of the records at level
// with message msg, so a test reads the number from the record rather than from where slog writes
// it.
func (l *busLogs) attempts(level, msg string) []int {
	var found []int
	for _, line := range l.lines() {
		if line == "" {
			continue
		}
		var record struct {
			Level   string
			Msg     string
			Attempt int
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			panic(fmt.Sprintf("decode the bus log record %q: %v", line, err))
		}
		if record.Level == level && record.Msg == msg && record.Attempt > 0 {
			found = append(found, record.Attempt)
		}
	}
	return found
}

// count is how many records with message msg the client named name has logged so far.
func (l *busLogs) count(name, msg string) int {
	found := 0
	for _, line := range l.lines() {
		if line == "" {
			continue
		}
		var record struct {
			Msg  string
			Name string
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			panic(fmt.Sprintf("decode the bus log record %q: %v", line, err))
		}
		if record.Name == name && record.Msg == msg {
			found++
		}
	}
	return found
}

// captureBusLogs is a logger of the test's own, writing JSON records, and the reader of what it
// writes.
func captureBusLogs() *busLogs {
	written := &logtest.Buffer{}
	return &busLogs{written: written, logger: slog.New(slog.NewJSONHandler(written, nil))}
}

// A reconnect in place keeps every subscription nats.go restored. After a server restart, nats.go
// re-sends each subscription's SUB on the connection it reconnected, so the subscription Subscribe
// returned still delivers, the durable's from the consumer the server kept on its file store;
// tearing it down to bind the consumer again races the server's own release of the consumer's
// push binding, which refuses the new bind with "consumer is already bound to a subscription" and
// logs a resubscribe failure at ERROR. Each message reaches its handler once: the server holds one
// subscription on each subject the messages go to, and a subscription delivers a message once, so
// the counts are final once both messages are in.
func TestAReconnectInPlaceKeepsTheSubscriptionsNATSRestored(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clientLogs := captureBusLogs()
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var durableDeliveries, roleDeliveries atomic.Int32
	durable, err := subscribeAllNotifications(client, func(message *natsgo.Msg) {
		durableDeliveries.Add(1)
		_ = message.Ack()
	}, natsgo.Durable("in-place-reconnect"), natsgo.DeliverNew(), natsgo.AckExplicit(), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("durable subscribe: %v", err)
	}
	deliverSubject := deliverSubjectOf(t, client, "in-place-reconnect")
	const roleSubject = "notifications.role.in-place-reconnect"
	role, err := client.SubscribeCore(roleSubject, func(*natsgo.Msg) { roleDeliveries.Add(1) }, "in-place-reconnect")
	if err != nil {
		t.Fatalf("role subscribe: %v", err)
	}
	reconnected := make(chan struct{}, 1)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		reconnected <- struct{}{}
		return nil
	})

	logs := clientLogs.fromHere()
	srv.Stop(t)
	srv.Start(t)
	testwait.Receive(t, "the reconnect to finish restoring the subscriptions", reconnected)
	if !durable.IsValid() || !role.IsValid() {
		t.Fatalf("a reconnect in place tore down the subscriptions Subscribe returned (durable valid %t, role valid %t)", durable.IsValid(), role.IsValid())
	}

	// The restarted server answers core NATS before JetStream is ready, so the publish is retried
	// until the stream acknowledges it. The message id makes a retry after a late acknowledgement
	// a duplicate the stream drops, so the stream holds the message once either way.
	testwait.Until(t, "the stream to acknowledge the publish to the durable after the restart (the last read is the publish's error)", func() (string, bool) {
		_, err := client.JS().Publish("notifications.github.test.in-place-reconnect", []byte(`{}`), natsgo.MsgId("in-place-reconnect"))
		return fmt.Sprint(err), err == nil
	})
	if err := client.Conn.Publish(roleSubject, []byte(`{}`)); err != nil {
		t.Fatalf("publish to the role lane: %v", err)
	}
	waitFor(t, "both deliveries after the restart", func() bool {
		return durableDeliveries.Load() >= 1 && roleDeliveries.Load() >= 1
	})
	awaitOneSubscriptionOn(t, srv, deliverSubject)
	awaitOneSubscriptionOn(t, srv, roleSubject)
	if durable, role := durableDeliveries.Load(), roleDeliveries.Load(); durable != 1 || role != 1 {
		t.Fatalf("deliveries after the restart: durable %d, role %d, want one each", durable, role)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a reconnect in place logged an error: %s", line)
	}
}

// A reconnect hook that fails after the client was stopped fails because of the stop: a SIGTERM
// that lands while the listener's rewatch hook runs closes the connection the hook is reading
// through. recover already reports that case as the stop; the reconnect path must too, at INFO
// with the error kept on the line. A hook that fails with the client still running is reported by
// how long the hooks have been uncovered, not by the single run that failed: a recovery runs them
// again within seconds (recoverUntilHealthy), so a failure it repairs is a WARN an operator need
// not act on, and the ERROR now means what it says, that the hooks have still not covered their
// connection event a whole bus.RepairGrace later and nothing is repairing the state behind them.
// The INFO line of the stop can hide neither.
func TestAReconnectHookFailureIsReportedByItsStallUnlessTheClientStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "after the stop", stop: true},
		{name: "without a stop", stop: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			// The stall is measured on this clock, so the test moves the grace itself rather than
			// waiting out a minute of it.
			clock := &reconnectErrClock{now: time.Now()}
			// The recovery's back-off between its runs of the hooks runs on the client's clock
			// (WithClock), which the row moves past that back-off rather than wait it out.
			recoveryClock := clocktest.New(time.Now())
			clientLogs := captureBusLogs()
			testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
			client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithReconnectErrClock(clock.Now), bus.WithClock(recoveryClock), bus.WithReconnectWait(shortReconnectWait), bus.WithLogger(clientLogs.logger))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			hooked := make(chan struct{}, 1)
			client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
				if tc.stop {
					// The shutdown begins while the hook is still running, and the hook's next
					// server request fails on the closed connection.
					client.Close()
				}
				// The recovery runs the failing hook again and again, and the test reads this
				// signal once, so a run that finds it unread goes on rather than blocking: a hook
				// stuck here would report no further failure, and the stall would never be seen.
				select {
				case hooked <- struct{}{}:
				default:
				}
				return errors.New("rewatch interest cache: nats: connection closed")
			})

			logs := clientLogs.fromHere()
			srv.Stop(t)
			srv.Start(t)
			testwait.Receive(t, "the reconnect to run its hook", hooked)
			if !tc.stop {
				const retried = "envoy nats reconnect hook failed; it is retried"
				const uncovered = "envoy nats reconnect hooks have not succeeded"
				waitFor(t, "the failed run reported at WARN", func() bool {
					return logs.lineAt("WARN", retried) != ""
				})
				if line := logs.lineAt("WARN", retried); !strings.Contains(line, "connection closed") {
					t.Fatalf("a hook failing under the grace was not logged at WARN with its error: %q\n%s", line, logs.String())
				}
				if line := logs.errorLine(); line != "" {
					t.Fatalf("a hook failing under bus.RepairGrace logged an error: %s", line)
				}
				// Past the grace the hooks have still not covered the reconnect. The recovery runs
				// them again with backoff, so the ERROR comes with the next run rather than at once:
				// the run of the attempt under way, or of the attempt after the recovery's back-off,
				// on the client's clock, which the row then ends.
				clock.Advance(bus.RepairGrace)
				waitForRecovery(t, recoveryClock, "the uncovered hooks reported at ERROR past bus.RepairGrace", func() bool {
					return logs.lineAt("ERROR", uncovered) != ""
				})
				if line := logs.lineAt("ERROR", uncovered); !strings.Contains(line, "connection closed") {
					t.Fatalf("the hooks uncovered past bus.RepairGrace were not logged at ERROR with the hook's error: %q\n%s", line, logs.String())
				}
				return
			}
			testwait.Until(t, "the stop to be reported, or an error logged (the last read is the log)", func() (string, bool) {
				logged := logs.String()
				return logged, strings.Contains(logged, "reconnect hooks cancelled") || logs.errorLine() != ""
			})
			if line := logs.errorLine(); line != "" {
				t.Fatalf("a hook failing after the stop logged an error: %s", line)
			}
			if !strings.Contains(logs.String(), "envoy nats reconnect hooks cancelled") || !strings.Contains(logs.String(), "connection closed") {
				t.Fatalf("the stop was not reported with its error at INFO: %s", logs.String())
			}
		})
	}
}
