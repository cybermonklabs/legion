package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func unsubscribeBody(t *testing.T, sessionID string, topics ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "topics": topics})
	if err != nil {
		t.Fatalf("marshal the unsubscribe: %v", err)
	}
	return string(body)
}

func TestAnUnsubscribeThroughANATSReconnectFailsByName(t *testing.T) {
	t.Parallel()
	const (
		machineID = "reconnect-unsubscribe"
		sessionID = "ses_reconnect_unsubscribe"
		topic     = "notifications.team.reconnect-unsubscribe"
	)
	server, listener := startShortBudgetReconnectFixture(t, machineID, consumerRegistration(sessionID, "epoch-1", topic))
	stopReconnectServer(t, server, listener)

	from := listener.Output.Len()
	answer := callReconnectRoute(t, listener, "/v1/interests/unsubscribe", unsubscribeBody(t, sessionID, topic))
	t.Logf("the unsubscribe during the outage answered %s", answer)
	if answer.err != nil || answer.status != http.StatusServiceUnavailable ||
		!strings.Contains(answer.body, "write the interest record "+sessionID) ||
		!strings.Contains(answer.body, reconnectingReason+": context deadline exceeded") {
		t.Fatalf("the unsubscribe during the outage answered %s, want 503 naming the interest write and the reconnect deadline", answer)
	}
	t.Log(waitChildRecord(t, listener, from, "listener unsubscribe", "session_id", sessionID))
	if output := listener.Output.String(); strings.Contains(output, reconnectBufferRefusal) {
		var raw strings.Builder
		for line := range strings.Lines(output) {
			if strings.Contains(line, reconnectBufferRefusal) {
				raw.WriteString("\n" + strings.TrimSuffix(line, "\n"))
			}
		}
		t.Errorf("the listener logged %q during the outage, want the reconnect named instead:%s", reconnectBufferRefusal, raw.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestReconnectRouteBudgetsFitTheClientAttempt(t *testing.T) {
	t.Parallel()
	if end := sendRequestBudget + knownRecordWriteTimeout; end >= contracts.ListenerCallTimeout {
		t.Errorf("registration including the final known-session record can take %s, want less than the client's %s attempt", end, contracts.ListenerCallTimeout)
	}
}

func newPromptSessionConsumerRig(t *testing.T, streamURL, consumerURL string) *sessionConsumerRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{streamURL}, bus.WithReplicas(1), bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm interest and role claim caches: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm session cache: %v", err)
	}
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener log:\n%s", logs.String())
		}
	})
	now := time.Unix(0, 0)
	cfg := listenerDeliveryHandlerConfig{client: client, registry: registry, sessions: sessions, logger: logger, machineID: "test-machine", now: func() time.Time { return now }}
	delivery, err := connectSessionDelivery([]string{consumerURL},
		inactiveThresholdFor(sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, logger, heldClient(t, bus.WithPromptReconnect(), bus.WithLogger(logger.Slog()))...)
	if err != nil {
		t.Fatalf("connect the listener's session consumers: %v", err)
	}
	t.Cleanup(delivery.close)
	delivery.relay = &recordingRelay{}
	deps := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery, delivery: &cfg})
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, cfg.machineID, logger)
	return &sessionConsumerRig{
		harness: listenerDeliveryHarness{client: client, registry: registry, sessions: sessions, logs: logs, config: cfg},
		deps:    deps,
		mux:     mux,
	}
}

func waitConsumerConnectionEvent(t *testing.T, rig *sessionConsumerRig, from int, event string) {
	t.Helper()
	testwait.Until(t, "the session-consumer connection to log "+event, func() (string, bool) {
		logs := rig.harness.logs.String()[from:]
		return logs, len(linesIn(logs, event, map[string]any{"name": "envoy-session-consumers"})) > 0
	})
}

func serveReconnectRequest(ctx context.Context, rig *sessionConsumerRig, method, path, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
	return recorder
}

func serveReconnectRoute(t *testing.T, rig *sessionConsumerRig, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := testwait.Context(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		if answer := serveReconnectRequest(ctx, rig, method, path, body); !testwait.PastGiveUp(ctx) {
			answered <- answer
		}
	}()
	return testwait.Receive(t, method+" "+path+" to answer", answered)
}

func registerReconnectSession(t *testing.T, rig *sessionConsumerRig, body string) {
	t.Helper()
	if answer := serveReconnectRoute(t, rig, http.MethodPost, "/v1/interests/subscribe", body); answer.Code != http.StatusOK {
		t.Fatalf("register the session: %d %s", answer.Code, answer.Body.String())
	}
}

type consumerCallCutRig struct {
	*sessionConsumerRig
	proxy *testnats.Proxy
	clock *clocktest.Fake
}

func newConsumerCallCutRig(t *testing.T) *consumerCallCutRig {
	t.Helper()
	_, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri)
	rig := &consumerCallCutRig{
		sessionConsumerRig: newPromptSessionConsumerRig(t, uri, proxy.URL()),
		proxy:              proxy,
		clock:              clocktest.New(time.Unix(0, 0)),
	}
	rig.deps.clock = rig.clock
	rig.deps.consumers.clock = rig.clock
	t.Cleanup(proxy.Restore)
	return rig
}

func (rig *consumerCallCutRig) restore(t *testing.T, sessionID string) {
	t.Helper()
	from := rig.harness.logs.Len()
	rig.proxy.Restore()
	waitConsumerConnectionEvent(t, rig.sessionConsumerRig, from, "envoy nats reconnected")
	if _, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the session consumer after reconnect: %v", err)
	}
}
