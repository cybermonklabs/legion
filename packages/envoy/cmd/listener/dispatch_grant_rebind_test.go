// The hub's auth service backs these rows, as it does the Dispatch-grant rows beside them
// (dispatch_grant_fresh_test.go), so the server-change soak leaves them out too.

//go:build !serverchange

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A fresh-mode listener beside Dispatch, on exactly Dispatch's grant, keeps its durable through a
// drop of the connection its generation is bound on. The drop is nats.go's own in-place reconnect
// of that connection, which a cut of the connection by the hub or the network also brings: the
// connection comes back under the same name, so the auth service grants it the same generation
// again, and the reconnect sends the binding again. Then the listener's reads of its durable follow
// that connection: the subscription it reports live (durableSubOK, the bind loop's and /healthz's
// read) is that connection's, /healthz answers 200 with the durable bound to it, the self-health
// monitor rebuilds nothing and never terminates, and every message published before, during and
// after the drop is delivered and acknowledged, none lost. A message the server sent into the
// dropped socket before it saw the drop is delivered again only once the durable's AckWait
// (consumerAckWait, 60 s) passes: in 3 of 10 runs the first message published during the drop
// was handled 60 s into the wait after it, and every message was then acknowledged.
// So the wait after the drop covers one AckWait, and the one before it does not need to.
//
// Control, an -overlay of durable.go that makes the row fail: durableSubOK reading the listener's
// own client in the fresh mode too (`return client.SubOK()`). The listener's own client holds no
// subscription of the durable there, so /healthz answers 503 "subscription inactive".
func TestAFreshListenerOnDispatchsGrantFollowsItsDurableThroughADroppedConnection(t *testing.T) {
	t.Parallel()
	hub := startDispatchGrantHub(t)
	ctx := t.Context()
	client, err := bus.ConnectOwningStream([]string{hub.url},
		bus.WithReplicas(1),
		bus.WithName("envoy-listener"),
		bus.WithConsumerNames(consumernames.ModeFresh),
		bus.WithEnvironment(hub.environment))
	if err != nil {
		t.Fatalf("connect the listener as Dispatch: %v", err)
	}
	t.Cleanup(client.Close)
	durable := bus.ListenerDurable(hub.machine)

	var (
		mu      sync.Mutex
		handled = map[uint64]int{}
		ackErrs []string
	)
	handler := func(msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil {
			mu.Lock()
			handled[meta.Sequence.Stream]++
			mu.Unlock()
		}
		if err := msg.AckSync(); err != nil {
			mu.Lock()
			ackErrs = append(ackErrs, err.Error())
			mu.Unlock()
		}
	}
	logger := logging.NewWithWriter("test", io.Discard)
	if _, err := bindListenerDurable(ctx, clock.Real(), client, durable, handler, logger, 100*time.Millisecond, 30*time.Second, nil); err != nil {
		t.Fatalf("the bind loop did not bind the durable on Dispatch's grant: %v", err)
	}
	monitor := startUnboundDurableMonitor(t, client, durable, logger, handler)

	// /healthz over the listener's deps; the caches are the admin's, which every grant reads.
	registry, err := store.Open(ctx, hub.admin, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(ctx, hub.admin, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ready); err != nil {
		t.Fatalf("wait for the interest cache: %v", err)
	}
	if err := sessions.WaitForCacheReady(ready); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	var deps atomic.Pointer[listenerDeps]
	deps.Store(&listenerDeps{client: client, registry: registry, sessions: sessions, caches: listenerCaches(registry, sessions, nil, nil), consumer: durable})
	healthz := func() (int, map[string]any) {
		recorder := httptest.NewRecorder()
		healthzHandler(&deps, nil, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}
	// followsTheBoundConnection reports, as one reading, whether the listener's reads of its durable
	// follow the connection its generation is bound on: that connection's subscription live, the
	// durable bound to its deliver subject, and /healthz answering 200.
	followsTheBoundConnection := func() (bool, string) {
		record, _, err := hub.records.Read(ctx, consumernames.DurableKey(durable))
		if err != nil {
			return false, fmt.Sprintf("read the durable's record: %v", err)
		}
		held := connsOf(client, durable).held(record.Current)
		if held == nil {
			return false, "the listener holds no connection for its current " + record.Current
		}
		if !durableSubOK(client, durable) {
			return false, "the durable's subscription does not read as live"
		}
		info, err := durableInfo(ctx, client, durable)
		if err != nil || !info.PushBound || info.Config.DeliverSubject != held.SubSubject() {
			return false, fmt.Sprintf("the durable is not bound to its connection's subscription (%v)", err)
		}
		if code, body := healthz(); code != http.StatusOK || body["status"] == "unhealthy" {
			return false, fmt.Sprintf("/healthz = %d %v", code, body)
		}
		return true, ""
	}
	awaitFollows := func(when string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		testwait.Until(t, when+": the listener to follow the bound connection", func() (string, bool) {
			ok, why := followsTheBoundConnection()
			if !ok && time.Now().After(deadline) {
				t.Fatalf("%s: %s", when, why)
			}
			return why, ok
		})
	}
	publisher, err := hub.admin.JetStream()
	if err != nil {
		t.Fatalf("the admin's publisher: %v", err)
	}
	var sent []uint64
	publish := func(n int) {
		t.Helper()
		for i := range n {
			subject := fmt.Sprintf("%sgithub.example.issue.%d", bus.NotificationTopicPrefix, len(sent)+i)
			ack, err := publisher.Publish(subject, []byte(`{}`))
			if err != nil {
				t.Fatalf("publish %s: %v", subject, err)
			}
			sent = append(sent, ack.Sequence)
		}
	}
	awaitHandled := func(when string, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		testwait.Until(t, when+": the listener to handle every message", func() ([]uint64, bool) {
			mu.Lock()
			var missing []uint64
			for _, seq := range sent {
				if handled[seq] == 0 {
					missing = append(missing, seq)
				}
			}
			mu.Unlock()
			if len(missing) != 0 && time.Now().After(deadline) {
				t.Fatalf("%s: messages %v were never delivered", when, missing)
			}
			return missing, len(missing) == 0
		})
	}

	awaitFollows("before the drop")
	publish(5)
	awaitHandled("before the drop", 30*time.Second)

	record, _, err := hub.records.Read(ctx, consumernames.DurableKey(durable))
	if err != nil {
		t.Fatalf("read the durable's record: %v", err)
	}
	held := connsOf(client, durable).held(record.Current)
	reconnects := held.Conn.Stats().Reconnects
	if err := held.Conn.ForceReconnect(); err != nil {
		t.Fatalf("drop the durable's connection: %v", err)
	}
	publish(5)
	deadline := time.Now().Add(20 * time.Second)
	testwait.Until(t, "the durable connection to reconnect after the drop", func() (uint64, bool) {
		count := held.Conn.Stats().Reconnects
		if count == reconnects && time.Now().After(deadline) {
			t.Fatal("the durable's connection never reconnected after the drop")
		}
		return count, count != reconnects
	})
	awaitFollows("after the drop")
	publish(5)
	awaitHandled("after the drop", consumerAckWait+30*time.Second)

	// None lost: the durable's ack floor reaches the last message, so every one was acknowledged.
	deadline = time.Now().Add(30 * time.Second)
	testwait.Until(t, "the durable acknowledgement floor to reach the last sent message", func() (*natsgo.ConsumerInfo, bool) {
		info, err := publisher.ConsumerInfo(bus.Stream, record.Current)
		ok := err == nil && info.AckFloor.Stream >= sent[len(sent)-1]
		if !ok && time.Now().After(deadline) {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("the durable's ack floor never reached %d (%v, %v); acknowledgements that failed: %q", sent[len(sent)-1], info, err, ackErrs)
		}
		return info, ok
	})
	if current := connsOf(client, durable).held(record.Current); current != held {
		t.Fatalf("the durable moved off the connection that reconnected: %p, want %p", current, held)
	}
	if monitor.terminated.Load() {
		t.Fatal("the self-health monitor terminated the listener over the drop")
	}
}
