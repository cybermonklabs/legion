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

const shortReconnectWait = 20 * time.Millisecond

func TestAServerRestartKeepsJetStreamStateTakenFromTheConnection(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReconnectWait(shortReconnectWait))...)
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
	waitFor(t, "the client to reconnect", func() bool { return client.Conn.Stats().Reconnects > 0 && client.Connected() })
	testwait.Until(t, "a KV handle taken before the restart to put once the client reconnected (the last read is the put's error)", func() (string, bool) {
		_, err := kv.Put("key", []byte("value"))
		return fmt.Sprint(err), err == nil
	})
}

func TestAPublishThatFailedWhileReconnectingIsNeverSent(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	proxy := startRelayProxy(t, uri)
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{proxy.url()}, bus.Answered(t, bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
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
	deadline := start.Add(bus.PublishBound)
	// The publish's own bound shares the Done of the bound Publish gives it and is due with it, and
	// the fake arms no timer for such a deadline, so one timer stands for both.
	clock.AwaitArmedAt(t, "the publish's bound", deadline)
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

func TestAPublishWhileReconnectingWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clock := clocktest.New(time.Now())
	waiting := make(chan struct{}, 1)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t,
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

func TestAReconnectDuringDrainClosesQuietly(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clientLogs := captureBusLogs()
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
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
	draining := subscription.StatusChanged(natsgo.SubscriptionDraining)
	drained := make(chan error, 1)
	go func() { drained <- client.Drain(15 * time.Second) }()
	testwait.Receive(t, "the drain to drain the delivery's subscription", draining)
	srv.Stop(t)
	srv.Start(t)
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

type busLogs struct {
	written *logtest.Buffer
	from    int
	logger  *slog.Logger
}

func (l *busLogs) String() string {
	return l.written.String()[l.from:]
}

func (l *busLogs) fromHere() *busLogs {
	return &busLogs{written: l.written, from: l.written.Len(), logger: l.logger}
}

func (l *busLogs) errorLine() string {
	return l.lineAt("ERROR", "")
}

func (l *busLogs) lines() []string {
	return strings.Split(l.String(), "\n")
}

func (l *busLogs) lineAt(level, fragment string) string {
	for _, line := range l.lines() {
		if strings.Contains(line, `"level":"`+level+`"`) && strings.Contains(line, fragment) {
			return line
		}
	}
	return ""
}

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

func captureBusLogs() *busLogs {
	written := &logtest.Buffer{}
	return &busLogs{written: written, logger: slog.New(slog.NewJSONHandler(written, nil))}
}

func TestAReconnectInPlaceKeepsTheSubscriptionsNATSRestored(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clientLogs := captureBusLogs()
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithReconnectWait(shortReconnectWait))...)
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
