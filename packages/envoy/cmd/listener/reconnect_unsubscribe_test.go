package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	for _, path := range []struct {
		name      string
		unchanged bool
	}{{"a full registration", false}, {"an unchanged heartbeat", true}} {
		t.Run(path.name+" judges its expired mail inside that time", func(t *testing.T) {
			t.Parallel()
			rig, proxy := expiryReadAheadRig(t)
			rig.join(t, expirySession)
			var standIn *sessionStandIn
			if path.unchanged {
				standIn = rig.attach(t, func(relayedFrame) []string { return []string{bus.RelayReplyReceived} })
				rig.comeBack(t, expiryReturn{})
			}
			lost := rig.store(t, contracts.LegacyAgentSubject(rig.sessionID))
			if standIn != nil {
				standIn.receive(t, 1)
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			fake := clocktest.New(time.Now())
			start := fake.Now()
			rig.deps.clock = fake
			holdRecordRead := func() *testnats.Withheld {
				return proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.KnownSessionBucket, `"last_by_subj":"`+testnats.KVSubject(bus.KnownSessionBucket, rig.sessionID)+`"`)
			}
			records := make(chan *testnats.Withheld, 1)
			rig.deps.afterRegistrationUnlock = func(string) {
				fake.Advance(sendRequestBudget - time.Millisecond)
				records <- holdRecordRead()
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			body := rig.registration(t, expiryReturn{})
			go func() { answered <- rig.send(t, body) }()
			record := testwait.Receive(t, "the registration to spend its budget", records)
			t.Cleanup(record.Release)
			testwait.Receive(t, "the registration to check its record", record.Held())
			judged := holdRecordRead()
			t.Cleanup(judged.Release)
			fake.Advance(knownRecordWriteTimeout - 100*time.Millisecond)
			record.Release()
			testwait.Receive(t, "the read of what the session is owed", judged.Held())
			fake.AwaitArmedAt(t, "the end of the registration's time for its expired mail", start.Add(sendRequestBudget+knownRecordWriteTimeout))
			fake.Set(start.Add(sendRequestBudget + knownRecordWriteTimeout))
			requireStatus(t, testwait.Receive(t, "the registration to answer", answered), http.StatusOK, "the registration whose expired mail was not judged in time")
			judged.Release()
			rig.deps.afterRegistrationUnlock = nil
			rig.deps.clock = clocktest.WithNow(clocktest.New(time.Now()), time.Now)
			rig.requireGaps(t, "at the next registration", expiryReturn{}, true, false)
		})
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
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm interest and role claim caches: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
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
	var answer *httptest.ResponseRecorder
	testwait.Returns(t, method+" "+path+" to answer", func() {
		answer = serveReconnectRequest(ctx, rig, method, path, body)
	})
	return answer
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

func (rig *consumerCallCutRig) unsubscribeInOutage(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	fake := rig.clock
	arrived := fake.Now()
	ctx := testwait.Context(t)
	disconnected := make(chan struct{})
	rig.deps.consumers.afterStoredRowRead = sync.OnceFunc(func() {
		rig.proxy.Cut()
		select {
		case <-disconnected:
		case <-ctx.Done():
		}
	})
	info := make(chan struct{})
	sawInfo := sync.OnceFunc(func() { close(info) })
	rig.deps.consumers.consumers.SetInfoFault(func(string) error {
		sawInfo()
		return nil
	})
	defer rig.deps.consumers.consumers.SetInfoFault(nil)
	from := rig.harness.logs.Len()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serveReconnectRequest(ctx, rig.sessionConsumerRig, http.MethodPost, "/v1/interests/unsubscribe", body)
	}()
	waitConsumerConnectionEvent(t, rig.sessionConsumerRig, from, "envoy nats disconnected")
	close(disconnected)
	testwait.Receive(t, "the filter write to enter the consumer Info call", info)
	deadline := arrived.Add(sendRequestBudget)
	fake.AwaitArmedAt(t, "the unsubscribe route budget", deadline)
	fake.Set(deadline.Add(time.Nanosecond))
	answer := testwait.Receive(t, "the unsubscribe 503 after its budget ended", answered)
	rig.deps.consumers.afterStoredRowRead = nil
	return answer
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

func TestAnUnsubscribeWhoseConsumerCallMeetsANATSReconnectFailsByName(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_unsubscribe_consumer_call"
		topic     = "notifications.team.unsubscribe-consumer-call"
	)
	rig := newConsumerCallCutRig(t)
	registerReconnectSession(t, rig.sessionConsumerRig, consumerRegistration(sessionID, "epoch-1", topic))
	recorder := rig.unsubscribeInOutage(t, unsubscribeBody(t, sessionID, topic))
	t.Logf("the unsubscribe whose consumer call met the reconnect answered %d %s", recorder.Code, strings.TrimSpace(recorder.Body.String()))
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), reconnectingReason+": context deadline exceeded") {
		t.Errorf("the unsubscribe answered %d %s, want 503 naming the reconnect at the route deadline", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(rig.harness.logs.String(), reconnectBufferRefusal) {
		t.Errorf("the listener logged %q, want the reconnect named instead", reconnectBufferRefusal)
	}
}

func TestTheRetryOfAnUnsubscribeThatEmptiedTheRecordAnswers200(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_unsubscribe_emptied_record"
		topic     = "notifications.team.unsubscribe-emptied-record"
	)
	rig := newConsumerCallCutRig(t)
	registerReconnectSession(t, rig.sessionConsumerRig, consumerRegistration(sessionID, "epoch-1", topic))
	get := func() *httptest.ResponseRecorder {
		return serveReconnectRoute(t, rig.sessionConsumerRig, http.MethodGet, "/v1/interests/"+sessionID, "")
	}
	read := get()
	if read.Code != http.StatusOK {
		t.Fatalf("GET /v1/interests/%s answered %d %s, want 200", sessionID, read.Code, read.Body.String())
	}
	var record struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &record); err != nil {
		t.Fatalf("decode the record %s: %v", read.Body.String(), err)
	}
	agentSubject := contracts.LegacyAgentSubject(sessionID)
	if !slices.Contains(record.Topics, agentSubject) || !slices.Contains(record.Topics, topic) {
		t.Fatalf("the record holds %v, want %s and %s among its topics", record.Topics, agentSubject, topic)
	}
	body := unsubscribeBody(t, sessionID, record.Topics...)

	first := rig.unsubscribeInOutage(t, body)
	t.Logf("the unsubscribe of every topic whose consumer call met the reconnect answered %d %s", first.Code, strings.TrimSpace(first.Body.String()))
	if first.Code != http.StatusServiceUnavailable || !strings.Contains(first.Body.String(), reconnectingReason) ||
		first.Header().Get("Retry-After") != "1" {
		t.Fatalf("the first attempt answered %d %s (Retry-After %q), want 503 naming %q with Retry-After 1",
			first.Code, first.Body.String(), first.Header().Get("Retry-After"), reconnectingReason)
	}
	if emptied := get(); emptied.Code != http.StatusOK || !strings.Contains(emptied.Body.String(), `"topics":[]`) {
		t.Fatalf("GET /v1/interests/%s after the first attempt answered %d %s, want 200 with topics []: that attempt emptied the record",
			sessionID, emptied.Code, emptied.Body.String())
	}
	rig.restore(t, sessionID)

	retry := serveReconnectRoute(t, rig.sessionConsumerRig, http.MethodPost, "/v1/interests/unsubscribe", body)
	t.Logf("the retry once NATS was back answered %d %s", retry.Code, strings.TrimSpace(retry.Body.String()))
	if retry.Code != http.StatusOK {
		t.Fatalf("the retry answered %d %s, want 200: the first attempt removed every topic", retry.Code, retry.Body.String())
	}
	var answer struct {
		Removed []string `json:"removed"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the retry's answer %s: %v", retry.Body.String(), err)
	}
	if !slices.Equal(answer.Removed, record.Topics) {
		t.Errorf("the retry answered removed %v (%s), want the topics it named, %v: the record holds none of them",
			answer.Removed, retry.Body.String(), record.Topics)
	}
	if emptied := get(); emptied.Code != http.StatusOK || !strings.Contains(emptied.Body.String(), `"topics":[]`) {
		t.Errorf("GET /v1/interests/%s after the retry answered %d %s, want 200 with topics []", sessionID, emptied.Code, emptied.Body.String())
	}
}
