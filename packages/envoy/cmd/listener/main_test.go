package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsversion"
)

func TestCIWaitReturnsUnavailableWhenListenerStops(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "ci-wait-shutdown")
	listener.waitHealthy(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}

	const subject = "notifications.github.example.repo.pr.42.checks"
	const path = "/v1/github/checks/wait?repo=example%2Frepo&pr=42&sha=1234567890abcdef1234567890abcdef12345678&timeout=1m"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, listenerOrigin(listener.port)+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	type answer struct {
		status int
		body   string
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		answered <- answer{status: response.StatusCode, body: string(body), err: err}
	}()
	consumer := testwait.Until(t, "the HTTP wait to have a pending JetStream pull", func() (string, bool) {
		select {
		case got := <-answered:
			t.Fatalf("HTTP wait answered before shutdown: %+v\n%s", got, listener.Output.String())
		default:
		}
		for info := range js.ConsumersInfo(bus.Stream, natsgo.Context(ctx)) {
			if info.Config.FilterSubject == subject && info.NumWaiting > 0 {
				return info.Name, true
			}
		}
		return "", false
	})

	listener.Terminate(t)
	got := testwait.Receive(t, "the pending HTTP response after SIGTERM", answered)
	listener.WaitExit(t, "SIGTERM")
	output := listener.Output.String()
	if got.err != nil || got.status != http.StatusServiceUnavailable || strings.TrimSpace(got.body) != `{"code":"listener_stopping","error":"check subscription unavailable"}` {
		t.Errorf("HTTP wait after SIGTERM returned %+v, want HTTP 503 listener_stopping with check subscription unavailable\n%s", got, output)
	}
	if strings.Contains(output, "http shutdown error") || !strings.Contains(output, "envoy-listener shutdown complete") {
		t.Errorf("listener did not finish HTTP shutdown within its grace period:\n%s", output)
	}
	if _, err := js.ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Errorf("JetStream consumer %s after shutdown: got %v, want consumer not found", consumer, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestStartingGate_Closed_Returns503(t *testing.T) {
	t.Parallel()
	handler := newStartingGate("v1", logging.NewWithWriter("test", io.Discard))

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest("GET", "/v1/interests/subscribe", nil))

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if body := rr.Body.String(); body != "{\"code\":\""+listenerwire.CodeServiceStarting+"\",\"error\":\"service starting\"}\n" {
		t.Fatalf("unexpected body: %q", body)
	}
}

func TestStartingGateLogsEachRefusedRequest(t *testing.T) {
	t.Parallel()
	var buf markedLog
	gate := newStartingGate("v1", logging.NewWithWriter("test", &buf))

	rr := httptest.NewRecorder()
	gate.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/messages/send", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed gate: status %d, want 503", rr.Code)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("one refused request logged %d lines, want 1:\n%s", len(lines), buf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("the refusal line is not JSON: %v\n%s", err, lines[0])
	}
	for field, want := range map[string]string{
		"msg":    "request refused while starting",
		"level":  "WARN",
		"gate":   "v1",
		"method": http.MethodPost,
		"path":   "/v1/messages/send",
	} {
		if record[field] != want {
			t.Fatalf("the refusal line's %s = %v, want %q: %s", field, record[field], want, lines[0])
		}
	}

	buf.Reset()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages/send", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	gate.open(mux)
	rr = httptest.NewRecorder()
	gate.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/messages/send", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("open gate: status %d, want 200", rr.Code)
	}
	if buf.Len() != 0 {
		t.Fatalf("a request the open gate served logged:\n%s", buf.String())
	}
}

// The start retries what a later attempt can get past, NATS not answering or not ready yet, and
// ends on anything else: a refused credential or a configuration the connect refuses before it
// dials would fail every attempt the same way. A server that ended the handshake because the
// CONNECT came after its auth_timeout, a slow link's doing, is one a later dial gets past, and so
// is the version read an owning client's ensure makes finding its connection closed
// (natsversion.ConnectedVersion, which wraps nats.ErrConnectionClosed there), and a request the bus
// names as sent while nats.go reconnects its connection (bus.ErrReconnecting), whatever nats.go's
// own words for it: a KV lookup's is that the server is too old for KV, since a connection that is
// reconnecting reports no server version.
func TestTheStartRetriesOnlyNATSConnectionErrors(t *testing.T) {
	t.Parallel()
	closed := testnats.Connect(t, testnats.URL(t))
	closed.Close()
	_, closedVersion := natsversion.ConnectedVersion(context.Background(), closed)
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{name: "connection closed during the handshake", err: io.EOF, retry: true},
		{name: "no server answered", err: natsgo.ErrNoServers, retry: true},
		{name: "a request timed out", err: fmt.Errorf("open bucket: %w", natsgo.ErrTimeout), retry: true},
		{name: "a JetStream request ran out of time", err: context.DeadlineExceeded, retry: true},
		{name: "no responders", err: natsgo.ErrNoResponders, retry: true},
		{name: "JetStream temporarily unavailable", err: &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}, retry: true},
		{name: "the server ended the handshake at its auth timeout", err: serverProtocolError("Authentication Timeout"), retry: true},
		{name: "the version read found the connection closed", err: closedVersion, retry: true},
		{name: "a request sent while nats.go reconnects", err: fmt.Errorf("open envoy_listener KV bucket: KV_envoy_listener STREAM.INFO: bus: %w: %w", bus.ErrReconnecting, bus.ErrNoServerVersion), retry: true},
		{name: "an answer that belongs to another request", err: fmt.Errorf("open bucket: %w", bus.ErrOtherAnswer), retry: true},
		{name: "a refused credential", err: natsgo.ErrAuthorization},
		{name: "a remote NATS refused", err: fmt.Errorf("%w: nats.example.test", bus.ErrRemoteNATS)},
		{name: "a JetStream refusal", err: &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10058, Description: "stream name already in use"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := natsConnectionError(tc.err); got != tc.retry {
				t.Fatalf("natsConnectionError(%v) = %t, want %t", tc.err, got, tc.retry)
			}
		})
	}
}

type serverProtocolError string

func TestDependencyHealthStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		terminal   bool
		statusCode int
		status     string
	}{
		{name: "transient", statusCode: http.StatusOK, status: "degraded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := dependencyHealth("session kv", errors.New("probe failed"), tc.terminal)
			if answer.code != tc.statusCode {
				t.Fatalf("status code = %d, want %d", answer.code, tc.statusCode)
			}
			if answer.body.Status != tc.status {
				t.Fatalf("status = %q, want %q", answer.body.Status, tc.status)
			}
		})
	}
}

func TestFullMux_StartingState(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("/v1/", newStartingGate("v1", logging.NewWithWriter("test", io.Discard)))

	for _, path := range []string{"/v1/sessions", "/v1/interests/"} {
		t.Run("GET "+path+" answers refilling", func(t *testing.T) {
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			assertListRefilling(t, rr.Result())
		})
	}

	for _, request := range []struct{ method, path string }{
		{http.MethodPost, "/v1/sessions"},
		{http.MethodDelete, "/v1/sessions/ses_x"},
		{http.MethodGet, "/v1/interests/ses_x"},
		{http.MethodPost, "/v1/interests/subscribe"},
	} {
		t.Run(request.method+" "+request.path+" answers service starting", func(t *testing.T) {
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest(request.method, request.path, nil))
			if body := rr.Body.String(); rr.Code != http.StatusServiceUnavailable || body != "{\"code\":\""+listenerwire.CodeServiceStarting+"\",\"error\":\"service starting\"}\n" {
				t.Fatalf("status %d body %q, want 503 service starting with code %q", rr.Code, body, listenerwire.CodeServiceStarting)
			}
			if retryAfter := rr.Header().Get("Retry-After"); retryAfter != "" {
				t.Fatalf("Retry-After = %q, want none", retryAfter)
			}
		})
	}
	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder"} {
		t.Run("POST "+path+" reports no claim written", func(t *testing.T) {
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, nil))
			var answer listenerwire.APIError
			if err := json.Unmarshal(rr.Body.Bytes(), &answer); err != nil || rr.Code != http.StatusServiceUnavailable || answer.Code != listenerwire.CodeRoleClaimNotWritten {
				t.Fatalf("status %d body %s, want a 503 marking no claim written: %v", rr.Code, rr.Body.String(), err)
			}
		})
	}
}

func setupPublishTestClient(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return setupPublishTestClientOn(t, testnats.URL(t), options...)
}

func setupPublishTestClientOn(t *testing.T, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	options = append(heldClient(t, bus.WithReplicas(1)), options...)
	client, err := bus.ConnectOwningStream([]string{uri}, options...)
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

func TestIsValidRole(t *testing.T) {
	t.Parallel()
	valid := []string{"legion-controller", "pi_dev", "r2d2", "a"}
	for _, role := range valid {
		if !roles.Valid(role) {
			t.Fatalf("expected role %q to be valid", role)
		}
	}

	invalid := []string{"", "Legion", "-bad", "bad.role", "bad role"}
	for _, role := range invalid {
		if roles.Valid(role) {
			t.Fatalf("expected role %q to be invalid", role)
		}
	}
}

func waitForRegistry(t *testing.T, registry *store.Registry) {
	t.Helper()
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	testwait.Until(t, "the interest copy to be served", func() (error, bool) {
		err := registry.Servable()
		return err, err == nil
	})
}

func waitForSessions(t *testing.T, sessions *session.SessionRegistry) {
	t.Helper()
	if err := sessions.WaitForCompleteRead(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session registry's cache: %v", err)
	}
}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	testwait.WithinPolling(t, listenerWaitBound(t), 50*time.Millisecond, desc, cond)
}

func listenerWaitBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, time.Minute, time.Second)
}

func listenerTestEnvelope(topic, dedupeKey string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        id.New(),
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      dedupeKey,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a summary of " + logTextWords,
		Payload:        `{"text":"` + logTextWords + `"}`,
		TraceID:        id.New(),
	}
}

func marshalListenerEnvelope(t *testing.T, item contracts.Envelope) []byte {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return data
}

func assertDeliveryException(t *testing.T, probe *natsgo.Subscription, original contracts.Envelope, reason string) contracts.Envelope {
	t.Helper()
	message, err := probe.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read delivery exception: %v", err)
	}
	var exception contracts.Envelope
	if err := json.Unmarshal(message.Data, &exception); err != nil {
		t.Fatalf("decode delivery exception: %v", err)
	}
	if err := exception.Validate(); err != nil {
		t.Fatalf("exception envelope validation: %v", err)
	}
	if exception.Source != "envoy" {
		t.Fatalf("exception source = %q, want envoy", exception.Source)
	}
	if exception.SourceEventID != original.EventID {
		t.Fatalf("exception source event = %q, want %q", exception.SourceEventID, original.EventID)
	}
	if exception.Topic != "notifications.envoy.exceptions."+original.Topic {
		t.Fatalf("exception topic = %q", exception.Topic)
	}
	var payload struct {
		OriginalTopic  string `json:"original_topic"`
		EventID        string `json:"event_id"`
		Reason         string `json:"reason"`
		PayloadSummary string `json:"payload_summary"`
		Payload        string `json:"payload"`
		DedupeKey      string `json:"dedupe_key"`
		Source         string `json:"source"`
		SourceSession  string `json:"source_session"`
	}
	if err := json.Unmarshal([]byte(exception.Payload), &payload); err != nil {
		t.Fatalf("decode exception payload: %v", err)
	}
	if payload.OriginalTopic != original.Topic {
		t.Fatalf("exception original topic = %q, want %q", payload.OriginalTopic, original.Topic)
	}
	if payload.EventID != original.EventID {
		t.Fatalf("exception event ID = %q, want %q", payload.EventID, original.EventID)
	}
	if payload.Reason != reason {
		t.Fatalf("exception reason = %q, want %q", payload.Reason, reason)
	}
	if payload.PayloadSummary != original.PayloadSummary {
		t.Fatalf("exception payload summary = %q, want %q", payload.PayloadSummary, original.PayloadSummary)
	}
	if payload.Payload != original.Payload {
		t.Fatalf("exception payload = %q, want %q", payload.Payload, original.Payload)
	}
	if payload.DedupeKey != original.DedupeKey {
		t.Fatalf("exception dedupe key = %q, want %q", payload.DedupeKey, original.DedupeKey)
	}
	if payload.Source != original.Source {
		t.Fatalf("exception source = %q, want %q", payload.Source, original.Source)
	}
	if payload.SourceSession != original.SourceSession {
		t.Fatalf("exception source session = %q, want %q", payload.SourceSession, original.SourceSession)
	}
	return exception
}

func TestTopicPrefix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		topic string
		want  string
	}{
		{"notifications.github.acme.widgets.issue.42.comment", "notifications.github"},
		{"notifications.agent.ses_abc123", "notifications.agent"},
		{"notifications.slack.T01.C02.message", "notifications.slack"},
		{"single", "single"},
		{"", ""},
	}
	for _, tc := range cases {
		got := metrics.TopicPrefix(tc.topic)
		if got != tc.want {
			t.Errorf("TopicPrefix(%q) = %q, want %q", tc.topic, got, tc.want)
		}
	}
}

const monitorTestInterval = time.Second

func TestRunSelfHealthMonitor_RetriesPastTransientFailures(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		logger := logging.New("test")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var probeCalls int32
		recovered := make(chan struct{}, 1)
		probe := func() error {
			if atomic.AddInt32(&probeCalls, 1) <= 3 {
				return errors.New("transient NATS timeout")
			}
			select {
			case recovered <- struct{}{}:
			default:
			}
			return nil
		}
		done := make(chan struct{})
		go func() {
			runSelfHealthMonitor(ctx, clock.Real(), logger, probe, nil, nil, nil, nil, monitorTestInterval, 3)
			close(done)
		}()

		testwait.Receive(t, "the probe to pass once the transient NATS failures are over", recovered)
		if got := atomic.LoadInt32(&probeCalls); got < 4 {
			t.Fatalf("probe calls = %d, want retry after the threshold", got)
		}
		cancel()
		testwait.Receive(t, "the monitor to stop after shutdown", done)
	})
}

func TestRunSelfHealthMonitor_KeepsADisconnectedListenerRunning(t *testing.T) {
	t.Parallel()
	const outageTicks = 100
	fault := errors.New("interest watcher stopped")
	for _, row := range []struct {
		name           string
		connectedProbe func(probe int32) bool
		rebuilds       int32
	}{
		{"every probe of the outage reads no connection", func(int32) bool { return false }, 0},
		{"the connection is lost at the probe after each rebuild", func(probe int32) bool { return probe%2 == 1 }, outageTicks},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				var probes, rebuilds atomic.Int32
				var connected, over atomic.Bool
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				terminatedAt := make(chan int32, 1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					runSelfHealthMonitor(ctx, clock.Real(), logging.New("test"),
						func() error {
							connected.Store(over.Load() || row.connectedProbe(probes.Add(1)))
							return fault
						},
						func(error) bool { return true },
						connected.Load,
						func() error { rebuilds.Add(1); return nil },
						func() { terminatedAt <- rebuilds.Load() }, monitorTestInterval, 3)
				}()
				testwait.Idle(t, outageTicks*monitorTestInterval+monitorTestInterval/2, "the monitor's ticker: a tick for each probe of the outage")
				select {
				case at := <-terminatedAt:
					t.Fatalf("the monitor ended a listener without a connection after %d probes and %d rebuilds; a restart gains it nothing and loses what it keeps", probes.Load(), at)
				default:
				}
				if got := rebuilds.Load(); got != row.rebuilds {
					t.Fatalf("rebuilds = %d in %d ticks of the outage, want %d", got, outageTicks, row.rebuilds)
				}
				over.Store(true)
				if got := testwait.Receive(t, "the monitor to end the listener for a fault that outlasts the outage", terminatedAt); got != row.rebuilds+3 {
					t.Fatalf("the monitor ended the listener after %d rebuilds with a connection, want 3", got-row.rebuilds)
				}
				testwait.Receive(t, "the monitor to return after terminating", done)
			})
		})
	}
}

func TestRunSelfHealthMonitor_DoesNotTerminateOnSustainedConnectedTransientFailure(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var probeCalls atomic.Int32
		probe := func() error {
			probeCalls.Add(1)
			return errors.New("interest kv: context deadline exceeded")
		}
		isUnrecoverable := func(error) bool { return false }
		connected := func() bool { return true }
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		terminated := make(chan struct{}, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runSelfHealthMonitor(ctx, clock.Real(), logging.New("test"), probe, isUnrecoverable, connected, nil,
				func() { terminated <- struct{}{} }, monitorTestInterval, 3)
		}()
		const ticks = 40
		testwait.Idle(t, ticks*monitorTestInterval, "the monitor's ticker: ticks that each read a failure while connected")
		select {
		case <-terminated:
			t.Fatalf("the monitor terminated after %d connected, non-terminal failures, which it must not count", probeCalls.Load())
		default:
		}
		if got := probeCalls.Load(); got < ticks {
			t.Fatalf("probe calls = %d, want at least %d", got, ticks)
		}
		cancel()
		testwait.Receive(t, "the monitor to stop after shutdown", done)
	})
}

func TestRunSelfHealthMonitor_MovesADeadInterestRegistryToTheLiveConnection(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registryConn, err := natsgo.Connect(client.Conn.ConnectedUrl())
	if err != nil {
		t.Fatalf("connect registry: %v", err)
	}
	t.Cleanup(registryConn.Close)
	registry, err := store.Open(t.Context(), bustest.Fixture(registryConn), store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	registryConn.Close()
	if err := registry.Ping(); err == nil {
		t.Fatal("the registry still answered after its connection closed")
	}

	monitorUntilRecovered(t, "the registry on the live connection",
		registry.Ping,
		func(err error) bool { return errors.Is(err, natsgo.ErrConnectionClosed) },
		client.Connected,
		func() error {
			return rewatchListenerKVWatchers(context.Background(), client.Conn, []listenerCache{{name: "interest", cache: registry}})
		},
	)

	writer := testnats.Connect(t, client.Conn.ConnectedUrl())
	t.Cleanup(writer.Close)
	other, err := store.Open(t.Context(), writer, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the registry as another listener: %v", err)
	}
	t.Cleanup(other.StopWatch)
	if _, err := other.Upsert(store.Interest{SessionID: "ses_after_move", MachineID: "other-listener"}, []string{"notifications.agent.ses_after_move"}); err != nil {
		t.Fatalf("subscribe through another listener: %v", err)
	}
	testwait.Until(t, "the moved registry's cache to see another listener's subscription", func() (string, bool) {
		interests, err := registry.List()
		if err != nil {
			t.Fatalf("list interests: %v", err)
		}
		return fmt.Sprintf("%d interests", len(interests)), slices.ContainsFunc(interests, func(interest store.Interest) bool {
			return interest.SessionID == "ses_after_move"
		})
	})
}

func TestRunSelfHealthMonitor_RebuildsTerminalWatcher(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	watcherConn, err := natsgo.Connect(client.Conn.ConnectedUrl())
	if err != nil {
		t.Fatalf("connect watcher: %v", err)
	}
	t.Cleanup(watcherConn.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(),
		bustest.Fixture(watcherConn),
		session.WithSessionReplicas(1),
		session.WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	watcherConn.Close()
	testwait.Eventually(t, "the session watcher to end once its connection closed", func() bool {
		return sessions.WatchErr() != nil
	})

	var rebuilds atomic.Int32
	monitorUntilRecovered(t, "the session watcher",
		sessions.Ping,
		func(err error) bool {
			return isUnrecoverableSelfHealthFailure(err, client, []listenerCache{{name: "session", cache: sessions}})
		},
		client.Connected,
		func() error {
			rebuilds.Add(1)
			return rewatchListenerKVWatchers(context.Background(), client.Conn, []listenerCache{{name: "session", cache: sessions}})
		},
	)
	if got := rebuilds.Load(); got != 1 {
		t.Fatalf("watcher rebuilds = %d, want 1", got)
	}
}

func TestRunSelfHealthMonitor_KeepsRunningThroughFaultsEachRebuildRepairs(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const interval = monitorTestInterval
		faults := []error{
			errors.New("ci KV watcher stopped"),
			errors.New("interest KV watcher stopped"),
			errors.New("durable consumer: consumer not found"),
			errors.New("session KV watcher stopped"),
		}
		var mu sync.Mutex
		var current error
		next := 0
		landsAt := time.Now()
		probe := func() error {
			mu.Lock()
			defer mu.Unlock()
			if current == nil && next < len(faults) && !time.Now().Before(landsAt) {
				current = faults[next]
				next++
			}
			return current
		}
		isTerminal := func(err error) bool { return err != nil }
		var rebuilds atomic.Int32
		rebuild := func() error {
			rebuilds.Add(1)
			mu.Lock()
			defer mu.Unlock()
			current = nil
			landsAt = time.Now().Add(interval / 2)
			return nil
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		terminated := make(chan struct{}, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runSelfHealthMonitor(ctx, clock.Real(), logging.New("test"), probe, isTerminal, func() bool { return true }, rebuild,
				func() { terminated <- struct{}{} }, interval, 3)
		}()

		testwait.Idle(t, time.Duration(len(faults)+2)*interval,
			"the monitor's ticker: one tick for each fault, which lands and is repaired in it, and two more, each of which would read a fault were one left")
		select {
		case <-terminated:
			t.Fatalf("the monitor terminated after %d repaired faults, each gone before the next landed", rebuilds.Load())
		default:
		}
		if got := rebuilds.Load(); got != int32(len(faults)) {
			t.Fatalf("rebuilds = %d, want %d: the monitor stopped rebuilding", got, len(faults))
		}
		cancel()
		testwait.Receive(t, "the monitor to stop after shutdown", done)
	})
}

func TestRunSelfHealthMonitor_ExitsAfterThreeRebuildsThatLeaveAFault(t *testing.T) {
	t.Parallel()
	stuck := errors.New("ci KV watcher stopped")
	deadline := errors.New("interest kv: context deadline exceeded")
	for _, tc := range []struct {
		name         string
		rebuildErr   error
		afterRebuild error
		wantError    error
	}{
		{name: "every rebuild fails", rebuildErr: errors.New("rewatch failed"), wantError: stuck},
		{name: "every rebuild reports success and leaves the fault", afterRebuild: stuck, wantError: stuck},
		{name: "the probe after every rebuild fails transiently", afterRebuild: deadline, wantError: deadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var logs logtest.Buffer
				var mu sync.Mutex
				rebuilt := false
				probe := func() error {
					mu.Lock()
					defer mu.Unlock()
					if rebuilt {
						rebuilt = false
						return tc.afterRebuild
					}
					return stuck
				}
				var rebuilds atomic.Int32
				rebuild := func() error {
					rebuilds.Add(1)
					mu.Lock()
					defer mu.Unlock()
					rebuilt = tc.rebuildErr == nil
					return tc.rebuildErr
				}
				terminated := make(chan struct{}, 1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", &logs),
						probe,
						func(err error) bool { return errors.Is(err, stuck) },
						func() bool { return true },
						rebuild,
						func() { terminated <- struct{}{} },
						monitorTestInterval,
						3,
					)
				}()
				testwait.Receive(t, "the monitor to terminate a fault three rebuilds left in place", terminated)
				testwait.Receive(t, "the monitor to return after terminating", done)
				if got := rebuilds.Load(); got != 3 {
					t.Fatalf("rebuilds = %d, want 3", got)
				}
				var terminal []string
				warned := false
				for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
					var record struct {
						Level string `json:"level"`
						Msg   string `json:"msg"`
						Error string `json:"error"`
					}
					if err := json.Unmarshal([]byte(line), &record); err != nil {
						t.Fatalf("log line %q is not JSON: %v", line, err)
					}
					if strings.HasPrefix(record.Msg, "self-health terminal failure threshold exceeded") {
						terminal = append(terminal, record.Error)
					}
					warned = warned || (tc.afterRebuild != nil && record.Level == "WARN" && record.Error == tc.afterRebuild.Error())
				}
				if len(terminal) != 1 || terminal[0] != tc.wantError.Error() {
					t.Fatalf("terminal lines name %q, want one naming %q", terminal, tc.wantError)
				}
				if tc.afterRebuild != nil && !warned {
					t.Fatalf("no WARN record carries the failed probe after a rebuild, %q", tc.afterRebuild)
				}
			})
		})
	}
}

func TestRunSelfHealthMonitor_ShutdownCutRebuildLogsNoError(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		stuck := errors.New("durable consumer not found")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var logs logtest.Buffer
		rebuild := func() error {
			cancel()
			return fmt.Errorf("rebind durable consumer: %w", context.Canceled)
		}
		var terminates atomic.Int32
		done := make(chan struct{})
		go func() {
			defer close(done)
			runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", &logs),
				func() error { return stuck },
				func(error) bool { return true },
				func() bool { return true },
				rebuild,
				func() { terminates.Add(1) },
				monitorTestInterval,
				3,
			)
		}()
		testwait.Receive(t, "the monitor to return after the shutdown cut its rebuild", done)
		if got := terminates.Load(); got != 0 {
			t.Fatalf("terminate calls = %d, want 0: a shutdown is not a failure to restart from", got)
		}
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var record struct {
				Level string `json:"level"`
				Msg   string `json:"msg"`
			}
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("log line %q is not JSON: %v", line, err)
			}
			if record.Level == "ERROR" || strings.HasPrefix(record.Msg, "self-health rebuild failed") {
				t.Fatalf("the shutdown-cut rebuild logged %q: an ordered shutdown writes no ERROR", line)
			}
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestRunSelfHealthMonitor_ShutdownCutProbeLogsNothing(t *testing.T) {
	t.Parallel()
	stuck := errors.New("interest watcher stopped")
	for _, row := range []struct {
		name    string
		probe   func(cancel func(), call int32) error
		rebuild func(cancel func()) func() error
		probes  int32
		allowed []string
	}{
		{
			name: "the tick's probe",
			probe: func(cancel func(), _ int32) error {
				cancel()
				return stuck
			},
			rebuild: func(func()) func() error { return nil },
			probes:  1,
			allowed: []string{"self-health monitor started"},
		},
		{
			name:  "a rebuild the shutdown cut short with no error",
			probe: func(func(), int32) error { return stuck },
			rebuild: func(cancel func()) func() error {
				return func() error { cancel(); return nil }
			},
			probes:  1,
			allowed: []string{"self-health monitor started", "self-health probe failed"},
		},
		{
			name: "the probe after a rebuild",
			probe: func(cancel func(), call int32) error {
				if call == 2 {
					cancel()
				}
				return stuck
			},
			rebuild: func(func()) func() error {
				return func() error { return nil }
			},
			probes:  2,
			allowed: []string{"self-health monitor started", "self-health probe failed", "self-health rebuild started"},
		},
		{
			name: "a healthy answer of the probe after a rebuild",
			probe: func(cancel func(), call int32) error {
				if call == 2 {
					cancel()
					return nil
				}
				return stuck
			},
			rebuild: func(func()) func() error {
				return func() error { return nil }
			},
			probes:  2,
			allowed: []string{"self-health monitor started", "self-health probe failed", "self-health rebuild started"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var logs logtest.Buffer
				var calls, terminates atomic.Int32
				done := make(chan struct{})
				go func() {
					defer close(done)
					runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", &logs),
						func() error { return row.probe(cancel, calls.Add(1)) },
						func(error) bool { return true },
						func() bool { return true },
						row.rebuild(cancel),
						func() { terminates.Add(1) },
						monitorTestInterval,
						1,
					)
				}()
				testwait.Receive(t, "the monitor to return after the shutdown cut its probe", done)
				if got := calls.Load(); got != row.probes {
					t.Fatalf("probes = %d, want %d: the monitor probed after the shutdown began", got, row.probes)
				}
				if got := terminates.Load(); got != 0 {
					t.Fatalf("terminate calls = %d, want 0: a shutdown is not a failure to restart from", got)
				}
				for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
					if line == "" {
						continue
					}
					var record struct {
						Msg string `json:"msg"`
					}
					if err := json.Unmarshal([]byte(line), &record); err != nil {
						t.Fatalf("log line %q is not JSON: %v", line, err)
					}
					if !slices.Contains(row.allowed, record.Msg) {
						t.Fatalf("the shutdown-cut probe logged %q: an ordered shutdown logs no failed probe", line)
					}
				}
			})
		})
	}
}

func TestRunSelfHealthMonitor_TakesNoTickOnceStopped(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const trials = 64
		const interval = 10 * time.Millisecond
		stuck := errors.New("durable consumer not found")
		probedAfterStop, terminatedAfterStop := 0, 0
		for range trials {
			ctx, cancel := context.WithCancel(context.Background())
			var probes, checks, terminates atomic.Int32
			held, release := make(chan struct{}), make(chan struct{})
			connected := func() bool {
				if checks.Add(1) == 1 {
					close(held)
					<-release
				}
				return true
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				runSelfHealthMonitor(ctx, clock.Real(), logging.NewWithWriter("test", io.Discard),
					func() error { probes.Add(1); return stuck },
					func(error) bool { return true },
					connected,
					nil,
					func() { terminates.Add(1) },
					interval,
					2,
				)
			}()
			testwait.Receive(t, "the connected check after the first probe", held)
			time.Sleep(2 * interval)
			cancel()
			close(release)
			testwait.Receive(t, "the stopped monitor to return", done)
			if probes.Load() > 1 {
				probedAfterStop++
			}
			if terminates.Load() > 0 {
				terminatedAfterStop++
			}
		}
		if probedAfterStop > 0 || terminatedAfterStop > 0 {
			t.Errorf("of %d monitors stopped while their next tick was due, %d probed again after the stop and %d terminated", trials, probedAfterStop, terminatedAfterStop)
		}
	})
}

func tickSelfHealthMonitor(t *testing.T, clk *clocktest.Fake, what string, ended <-chan string) string {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		armed := clk.Armed()
		select {
		case report := <-ended:
			return report, true
		default:
		}
		if len(armed) == 0 {
			return fmt.Sprintf("the monitor working on its tick at %s", clk.Now().Format(time.TimeOnly)), false
		}
		clk.Set(armed[0])
		return fmt.Sprintf("moved to the tick at %s", armed[0].Format(time.TimeOnly)), false
	})
}

func monitorUntilRecovered(t *testing.T, what string, probe func() error, isUnrecoverable func(error) bool, connected func() bool, rebuild func() error) {
	t.Helper()
	clk := clocktest.New(time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan string, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(
			ctx,
			clk,
			logging.New("test"),
			func() error {
				err := probe()
				if err == nil {
					select {
					case ended <- "recovered":
					default:
					}
				}
				return err
			},
			isUnrecoverable,
			connected,
			rebuild,
			func() { ended <- "terminated" },
			monitorTestInterval,
			3,
		)
	}()
	if report := tickSelfHealthMonitor(t, clk, "the self-health monitor to recover "+what, ended); report != "recovered" {
		t.Fatalf("the monitor terminated instead of recovering %s", what)
	}
	cancel()
	testwait.Receive(t, "the monitor to return after its cancel", done)
}

func setupTestNATS(t *testing.T) *bus.Client {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	bustest.Fixture(client.Conn)
	return client
}

const listenerTestParallelism = 8

// If this test fails because it is brittle, delete it.
func TestTheRegistrysLastSeenMemoryOutlastsWhatTheListenerReadsItFor(t *testing.T) {
	t.Parallel()
	if allowance := store.InterestReapAllowance(store.InterestReapGrace); session.LastSeenMemory <= allowance {
		t.Fatalf("session.LastSeenMemory is %s and the reaper leaves a gone session's row unchanged for %s, so a row not yet stopped can have no last heartbeat", session.LastSeenMemory, allowance)
	}
	if session.LastSeenMemory <= session.GoneHorizon {
		t.Fatalf("session.LastSeenMemory is %s and the gone horizon is %s, so a refusal for a session that has just gone cannot say when it was last seen", session.LastSeenMemory, session.GoneHorizon)
	}
}
