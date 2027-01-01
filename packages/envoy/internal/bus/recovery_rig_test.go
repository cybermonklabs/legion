package bus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func startNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	return testnats.Start(t)
}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	testwait.Until(t, desc, func() (struct{}, bool) { return struct{}{}, cond() })
}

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

func callbackLinesWritten() bool {
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, bus.CallbackLinesWriterName+"(") {
			return false
		}
	}
	return true
}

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

func awaitOneSubscriptionOn(t *testing.T, srv *testnats.Server, subject string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to hold one subscription on %s", subject), func() ([]string, bool) {
		held := subscriptionsOn(t, srv, subject)
		return held, len(held) == 1
	})
}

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

func failIfReturned[A any](t *testing.T, call, what string, answered <-chan A) {
	t.Helper()
	failIfReturnedWithin(context.Background(), t, call, what, answered)
}

func failIfReturnedWithin[A any](ctx context.Context, t *testing.T, call, what string, answered <-chan A) {
	t.Helper()
	select {
	case answer := <-answered:
		if testwait.PastGiveUp(ctx) {
			return
		}
		t.Fatalf("%s returned before %s, and answered %+v", call, what, answer)
	default:
	}
}

func allNotificationsDurable(t *testing.T, client *bus.Client, durable string, policy natsgo.DeliverPolicy) string {
	t.Helper()
	config := natsgo.ConsumerConfig{
		Durable:        durable,
		DeliverSubject: client.Connection().NewInbox(),
		DeliverPolicy:  policy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s: %v", durable, err)
	}
	return durable
}

func subscribeAllNotifications(t *testing.T, client *bus.Client, name string, handler natsgo.MsgHandler) *natsgo.Subscription {
	t.Helper()
	durable := allNotificationsDurable(t, client, name, natsgo.DeliverNewPolicy)
	sub, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: durable}, handler)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	return sub
}

func closedConnectionIsReplacedOnce(t *testing.T, through func(uri string) []bus.ConnectOption) {
	srv, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	const name = "replaced-once"
	byName := serverConnections(t, srv)
	connections := func() int {
		t.Helper()
		return len(byName()[name])
	}
	settle := func(want int, when string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d connection(s) open %s", want, when), func() (int, bool) {
			open := connections()
			return open, open == want
		})
	}

	logs := captureBusLogs()
	options := bus.Answered(t, bus.WithReplicas(1), bus.WithName(name), bus.WithLogger(logs.logger))
	if through != nil {
		options = append(options, through(uri)...)
	} else {
		options = append(options, bus.WithEnvironment(lookupOf(nil)))
	}
	client, err := bus.ConnectOwningStream([]string{uri}, options...)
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
		waitFor(t, fmt.Sprintf("the recovery close %d started to end", rounds), func() bool {
			return logs.count(name, "envoy nats recovery successful") == rounds
		})
		settle(1, "once the publish and the recovery have replaced the closed one")
		if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("observer flush: %v", err)
		}
		done := make(chan struct{})
		if err := observer.Barrier(func() { close(done) }); err != nil {
			t.Fatalf("queue the publish observation barrier: %v", err)
		}
		testwait.Receive(t, "queued publish observations to finish", done)
		if got := arrivals(key); got != 1 {
			t.Fatalf("the publish after close %d arrived %d times, want 1", rounds, got)
		}
	}
	t.Logf("close %d raced: the publish and the recovery each replaced the closed connection", rounds)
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
