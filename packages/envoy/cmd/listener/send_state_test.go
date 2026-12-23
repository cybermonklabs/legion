package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const sendStateSender = "ses_state_sender"

type knownSessionRig struct {
	*sessionConsumerRig
	known *session.KnownSessions
	url   string
	clock *listenerClock
}

func newKnownSessionRig(t *testing.T, options ...bus.ConnectOption) *knownSessionRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, append([]bus.ConnectOption{bus.WithReplicas(1), answeredRequests(t)}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return newKnownSessionRigOn(t, client, url)
}

func newKnownSessionRigOn(t *testing.T, client *bus.Client, url string) *knownSessionRig {
	t.Helper()
	return newKnownSessionRigWith(t, client, url, nil)
}

func newKnownSessionRigWith(t *testing.T, client *bus.Client, url string, deliveryOptions []bus.ConnectOption, stores ...store.OpenOption) *knownSessionRig {
	t.Helper()
	rig := &knownSessionRig{sessionConsumerRig: newSessionConsumerRigOnHarness(t, newListenerDeliveryHarnessWith(t, client, stores), url, url, nil, deliveryOptions), url: url, clock: &listenerClock{now: time.Now()}}
	rig.known = openKnownSessionsOn(t, client.Conn, rig.clock.Now)
	rig.deps.known = rig.known
	rig.deps.confirmed = newConfirmedRecord(t)
	return rig
}

const backgroundReadsHeld = time.Hour

func newQuietKnownSessionRig(t *testing.T, options ...bus.ConnectOption) *knownSessionRig {
	t.Helper()
	return newQuietKnownSessionRigWith(t, options, nil)
}

func newQuietKnownSessionRigWith(t *testing.T, options, deliveryOptions []bus.ConnectOption) *knownSessionRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(1),
		bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigWith(t, client, url, deliveryOptions)
	held := kvwatch.WithStreamProbeInterval(backgroundReadsHeld)
	replaceWatcher(t, rig.harness.registry, "watcher", "interest registry", unwrappedKV, held)
	replaceWatcher(t, rig.harness.registry, "roleWatcher", "role claims", unwrappedKV, held)
	replaceWatcher(t, rig.harness.sessions, "watcher", "session registry", unwrappedKV, held)
	replaceWatcher(t, rig.known, "watcher", "known session store", unwrappedKV, held)
	testwait.Eventually(t, "every cache on the listener's connection to complete its first read", func() bool {
		return rig.harness.registry.Servable() == nil && rig.harness.registry.RoleViewErr() == nil &&
			rig.harness.sessions.Servable() == nil && rig.known.Opened()
	})
	return rig
}

func openKnownSessionsOn(t *testing.T, conn *natsgo.Conn, clock func() time.Time, options ...session.KnownSessionsOption) *session.KnownSessions {
	t.Helper()
	known, err := session.OpenKnownSessions(t.Context(), bustest.Fixture(conn), append([]session.KnownSessionsOption{
		session.WithKnownSessionReplicas(1),
		session.WithKnownSessionClock(clock),
		session.WithKnownSessionOpenWait(untilGiveUp(t)),
		session.WithKnownSessionServeWait(untilGiveUp(t)),
	}, options...)...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the known-session store to open its bucket and complete its first read", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	return known
}

func (rig *sessionConsumerRig) register(t *testing.T, sessionID string, fields map[string]any) {
	t.Helper()
	body := map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"title":           "a checked session",
		"topics":          []string{},
		"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + sessionID},
	}
	maps.Copy(body, fields)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rig.post(t, "/v1/interests/subscribe", string(encoded))
}

func deliveryModes(fields map[string]any) map[string]any {
	registration := map[string]any{"capabilities": []string{"aside", "btw", "steer"}}
	maps.Copy(registration, fields)
	return registration
}

func (rig *knownSessionRig) stop(t *testing.T, sessionID string) {
	t.Helper()
	stopSession(t, rig.mux, sessionID, "")
	if _, err := rig.deps.sessions.Get(sessionID); err == nil {
		t.Fatalf("%s still holds a session entry, so it did not stop", sessionID)
	}
	if delivery := rig.deps.consumers; delivery != nil && !delivery.deletes.wait(testwait.Context(t)) {
		t.Fatalf("the consumer delete of %s that its stop started did not end within the shared give-up", sessionID)
	}
}

func (rig *knownSessionRig) record(t *testing.T, sessionID string) session.KnownSession {
	t.Helper()
	stored, known := rig.known.Get(sessionID)
	if !known {
		t.Fatalf("the known-session store holds no record of %s", sessionID)
	}
	return stored
}

type sendAnswer struct {
	status  int
	raw     string
	elapsed time.Duration

	EventID        string `json:"event_id"`
	Recipient      string `json:"recipient"`
	RecipientState string `json:"recipient_state"`
	State          string `json:"state"`
	LastSeen       int64  `json:"last_seen"`
	Error          string `json:"error"`
}

func sendRequest(t *testing.T, target string, fields map[string]any) *http.Request {
	t.Helper()
	body := map[string]any{
		"target_session": target,
		"source":         "agent",
		"source_session": sendStateSender,
		"message":        "are you there?",
	}
	maps.Copy(body, fields)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return postJSON("/v1/messages/send", string(encoded))
}

func readSendAnswer(t *testing.T, recorder *httptest.ResponseRecorder) sendAnswer {
	t.Helper()
	answer := sendAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the send answer %s: %v", answer.raw, err)
	}
	return answer
}

func sendThroughRoutes(t *testing.T, mux *http.ServeMux, target string, fields map[string]any) sendAnswer {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := sendRequest(t, target, fields)
	started := time.Now()
	mux.ServeHTTP(recorder, request)
	elapsed := time.Since(started)
	answer := readSendAnswer(t, recorder)
	answer.elapsed = elapsed
	return answer
}

func (rig *knownSessionRig) send(t *testing.T, target string, fields map[string]any) sendAnswer {
	t.Helper()
	return sendThroughRoutes(t, rig.mux, target, fields)
}

func (rig *knownSessionRig) sendInBackground(t *testing.T, target string, fields map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return serveInBackground(rig.mux, sendRequest(t, target, fields))
}

func serveInBackground(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	return answered
}

func (rig *knownSessionRig) stillClock() *clocktest.Fake {
	fake := clocktest.New(time.Now())
	rig.deps.clock = fake
	rig.deps.consumers.clock = fake
	return fake
}

func (rig *knownSessionRig) sendOnStillClock(t *testing.T, target string, fields map[string]any) sendAnswer {
	t.Helper()
	return readSendAnswer(t, testwait.Receive(t, "the send to "+target+" to answer with the routes' clock unmoved",
		rig.sendInBackground(t, target, fields)))
}

func (a sendAnswer) requireAnswer(t *testing.T, what, state string, recipientState session.State) {
	t.Helper()
	if a.status != http.StatusOK || a.State != state || a.RecipientState != string(recipientState) {
		t.Fatalf("%s: status %d, body %s; want 200 state %s recipient_state %s",
			what, a.status, a.raw, state, recipientState)
	}
}

func (rig *knownSessionRig) registryRoute(t *testing.T, sessionID, query string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/registry/"+sessionID+query, nil))
	return recorder
}

// sessionsRoute reads GET /v1/sessions, with query appended as it stands ("" for no selector at
// all), and answers its rows by session id, failing the test on any answer but a 200.
func (rig *knownSessionRig) sessionsRoute(t *testing.T, query string) map[string]listenerwire.SessionInfo {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions"+query, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions%s: status %d, body %s; want 200", query, recorder.Code, recorder.Body.String())
	}
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET /v1/sessions%s: %s: %v", query, recorder.Body.String(), err)
	}
	listed := make(map[string]listenerwire.SessionInfo, len(rows))
	for _, row := range rows {
		listed[row.SessionID] = row
	}
	return listed
}

func (rig *knownSessionRig) storedOn(t *testing.T, subject string) uint64 {
	t.Helper()
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

func secondListenerBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", "-X main.storeRequestWaitBuild=" + processStoreRequestWait.String()},
	})
}

func startSecondListener(t *testing.T, uri string, env ...string) {
	t.Helper()
	second := startListenerProcess(t, secondListenerBinary(t), uri, "another-machine", env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the second listener's output:\n%s", second.Output.String())
		}
	})
	second.waitHealthy(t)
}

func awaitNoRelaySubscriber(t *testing.T, uri, sessionID string) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	testnats.AwaitNoSubscription(t, conn, bus.DeliverSubject(sessionID))
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it requires the send to answer within 1.5 s of a session whose connection closed, half a second past the probe's 1 s connectionProbeTimeout. The routes are put back on the real clock, which the rig holds: the row measures the probe's 1 s on it, and the route's budget, the record's write and the holder reads stay margins in this row. The listener client's own timers and its bound on an acknowledgement are held to the give-up (heldToTheGiveUp), so no bucket call or publish the row needs answered ends at a bound of the bus's on the machine's clock.
func TestASendReadsASessionWhoseConnectionClosedUnderItsEntryAsUnresponsive(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	startSecondListener(t, rig.url)

	const checked = "ses_cut_connection"
	proxy := testnats.StartProxy(t, rig.url)
	plugin := startSessionStandInOn(t, testnats.Connect(t, proxy.URL()), checked, answerDone)
	rig.register(t, checked, deliveryModes(nil))

	connected := rig.send(t, checked, nil)
	connected.requireAnswer(t, "a send to a session whose plugin holds its relay subject", sessionStateConnected, session.Live)
	if probed := plugin.probed.Load(); probed != 1 {
		t.Fatalf("the plugin was probed %d times, want once", probed)
	}
	entry := rig.entry(t, checked)

	proxy.Cut()
	awaitNoRelaySubscriber(t, rig.url, checked)
	unanswered := rig.send(t, checked, nil)

	unanswered.requireAnswer(t, "a send to a session whose connection closed under its standing entry", "", session.Unresponsive)
	if unanswered.LastSeen != entry.UpdatedAt {
		t.Fatalf("the unresponsive answer's last_seen = %d, want the entry's updated_at %d: %s",
			unanswered.LastSeen, entry.UpdatedAt, unanswered.raw)
	}
	if unanswered.elapsed > 1500*time.Millisecond {
		t.Fatalf("the send answered unresponsive after %s, want within 1.5s", unanswered.elapsed)
	}
	t.Logf("the send to a session whose connection closed answered unresponsive after %s", unanswered.elapsed)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it requires the send whose probe the server denies to answer within 1.5 s, half a second past the probe's 1 s connectionProbeTimeout.
func TestASendAnswersConnectedWhenTheListenerMayNotProbe(t *testing.T) {
	_, uri := testnats.StartConfig(t, listenerGrant(bus.DeliverSubjectPrefix+">"), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newKnownSessionRigOn(t, client, uri)
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	startSecondListener(t, uri)

	const denied = "ses_denied_probe"
	plugin := startSessionStandIn(t, uri, denied, answerDone)
	rig.register(t, denied, deliveryModes(nil))

	answer := rig.send(t, denied, nil)

	answer.requireAnswer(t, "a send whose probe the server denies", sessionStateConnected, session.Live)
	if answer.elapsed > 1500*time.Millisecond {
		t.Fatalf("the denied probe answered after %s, want within 1.5s", answer.elapsed)
	}
	if probed := plugin.probed.Load(); probed != 0 {
		t.Fatalf("the plugin was probed %d times, so the publish was not denied", probed)
	}
	if logs := rig.harness.logs.String(); !strings.Contains(logs, "listener connection probe did not complete; the session counts as connected") {
		t.Fatalf("the denial was not logged:\n%s", logs)
	}
	t.Logf("the send whose probe was denied answered connected after %s", answer.elapsed)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it requires the send to an entry it must not probe to answer within 900 ms, just under the probe's 1 s connectionProbeTimeout. The routes are put back on the real clock, which the rig holds: the row measures the probe's 1 s on it, and the route's budget, the record's write and the holder reads stay margins in this row. The listener client's own timers and its bound on an acknowledgement are held to the give-up (heldToTheGiveUp), so no bucket call or publish the row needs answered ends at a bound of the bus's on the machine's clock.
func TestASendToAnEntryWithoutConsumerDeliveryIsNotProbed(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	startSecondListener(t, rig.url)

	const older = "ses_older_entry"
	storeSessionHeartbeat(t, rig.harness.client, older, rig.harness.sessionClock.Now())
	if entry, err := rig.harness.sessions.Refresh(testwait.Context(t), older); err != nil || entry.Delivery != "" {
		t.Fatalf("the entry written straight into the bucket reads %+v (error %v), want one recording no delivery", entry, err)
	}

	answer := rig.send(t, older, nil)
	answer.requireAnswer(t, "a send to an entry without consumer delivery", sessionStateConnected, session.Live)
	if answer.elapsed > 900*time.Millisecond {
		t.Fatalf("the send answered after %s, so it waited on a probe", answer.elapsed)
	}

	rig.register(t, older, nil)
	if entry := rig.entry(t, older); entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("the registration left the entry %+v, want consumer delivery", entry)
	}
	probed := rig.send(t, older, nil)
	probed.requireAnswer(t, "the same session in consumer mode, nothing on its relay subject", "", session.Unresponsive)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it requires the send to answer within the 3.5 s sendRequestBudget after a probe that waits out its 1 s connectionProbeTimeout. The routes are put back on the real clock, which the rig holds: the row measures the probe's 1 s on it, and the route's budget, the record's write and the holder reads stay margins in this row. The listener client's own timers and its bound on an acknowledgement are held to the give-up (heldToTheGiveUp), so no bucket call or publish the row needs answered ends at a bound of the bus's on the machine's clock.
func TestASilentRelaySubscriberReadsConnected(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	startSecondListener(t, rig.url)

	const quiet = "ses_silent_subscriber"
	rig.register(t, quiet, deliveryModes(nil))
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	heard := make(chan *natsgo.Msg, 4)
	if _, err := conn.Subscribe(bus.DeliverSubject(quiet), func(msg *natsgo.Msg) { heard <- msg }); err != nil {
		t.Fatalf("subscribe the silent subscriber: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the silent subscriber: %v", err)
	}

	answer := rig.send(t, quiet, nil)

	answer.requireAnswer(t, "a send to a session whose relay subscriber never answers", sessionStateConnected, session.Live)
	if answer.elapsed < connectionProbeTimeout || answer.elapsed > sendRequestBudget {
		t.Fatalf("the send answered after %s, want after the probe's %s of silence and inside the %s budget",
			answer.elapsed, connectionProbeTimeout, sendRequestBudget)
	}
	const markerHeader = "Envoy-Test-Marker"
	marker := natsgo.NewMsg(bus.DeliverSubject(quiet))
	marker.Header.Set(markerHeader, "1")
	if err := rig.harness.client.Conn.PublishMsg(marker); err != nil {
		t.Fatalf("publish the marker on %s's relay subject: %v", quiet, err)
	}
	msg := testwait.Receive(t, "the silent subscriber to hear the send's probe or the marker after it", heard)
	if msg.Header.Get(markerHeader) != "" {
		t.Fatal("the silent subscriber heard the marker first, so the send did not probe it")
	}
	if got := msg.Header.Get(bus.ConnectionProbeHeader); got != "1" {
		t.Fatalf("the probe carried %s: %q, want 1", bus.ConnectionProbeHeader, got)
	}
	if len(msg.Header) != 1 {
		t.Fatalf("the probe carried the headers %v, want %s alone", msg.Header, bus.ConnectionProbeHeader)
	}
	for _, frameHeader := range []string{bus.RelayHeaderSubject, bus.RelayHeaderStreamSeq, bus.RelayHeaderStreamID, bus.RelayHeaderDelivered, bus.RelayHeaderStoredAt} {
		if value := msg.Header.Get(frameHeader); value != "" {
			t.Fatalf("the probe carried the relay frame header %s: %q", frameHeader, value)
		}
	}
	if len(msg.Data) != 0 {
		t.Fatalf("the probe carried a body of %d bytes, want none", len(msg.Data))
	}
	if msg.Reply == "" {
		t.Fatal("the probe carried no reply subject, so nothing could answer it")
	}
	if next := testwait.Receive(t, "the silent subscriber to hear the marker sent after the answer", heard); next.Header.Get(markerHeader) == "" {
		t.Fatalf("the silent subscriber heard %v before the marker, after the probe: the send probed it more than once", next.Header)
	}
	t.Logf("the send to a silent relay subscriber answered connected after %s", answer.elapsed)
}

func TestASendToASessionNeitherStoreKnowsIsTheNotFound(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)

	unknown := rig.send(t, "ses_never_registered", nil)
	if unknown.status != http.StatusNotFound {
		t.Fatalf("a send to a session neither store knows: status %d, body %s; want 404", unknown.status, unknown.raw)
	}
	if !strings.HasPrefix(unknown.Error, contracts.NoLiveSession+" ses_never_registered") {
		t.Fatalf("the 404 reads %q, want it to open with the session it names", unknown.Error)
	}

	const aged = "ses_aged_out"
	rig.register(t, aged, nil)
	rig.stop(t, aged)
	young := rig.send(t, aged, nil)
	young.requireAnswer(t, "a send to a session with a fresh record", sessionStateStopped, session.Gone)

	rig.clock.Advance(session.KnownSessionRetention + time.Hour)
	if _, known := rig.known.Get(aged); known {
		t.Fatalf("the store still answers a record of %s past its retention, so the route's answer shows nothing", aged)
	}
	old := rig.send(t, aged, nil)
	if old.status != http.StatusNotFound {
		t.Fatalf("a send to a session whose record aged out: status %d, body %s; want 404", old.status, old.raw)
	}
	if !strings.HasPrefix(old.Error, contracts.NoLiveSession+" "+aged) {
		t.Fatalf("the 404 reads %q, want it to open with the session it names", old.Error)
	}
}

func TestASendToAStoppedSessionIsJudgedByItsRecordsCapabilities(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	const steerFrame = `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`

	for _, each := range []struct {
		name         string
		sessionID    string
		capabilities []string
		wantStatus   int
		wantError    string
	}{
		{"the record advertises the mode", "ses_record_steers", []string{"aside", "steer"}, http.StatusOK, ""},
		{"the record advertises another mode", "ses_record_btw", []string{"btw"}, http.StatusForbidden,
			"session ses_record_btw (a checked session) does not advertise steer"},
		{"the record carries no capabilities", "ses_record_silent", nil, http.StatusOK, ""},
	} {
		t.Run(each.name, func(t *testing.T) {
			fields := map[string]any{}
			if each.capabilities != nil {
				fields["capabilities"] = each.capabilities
			}
			rig.register(t, each.sessionID, fields)
			rig.stop(t, each.sessionID)

			answer := rig.send(t, each.sessionID, map[string]any{"payload": steerFrame})

			if answer.status != each.wantStatus {
				t.Fatalf("a steer send to %s: status %d, body %s; want %d",
					each.sessionID, answer.status, answer.raw, each.wantStatus)
			}
			if each.wantError != "" && answer.Error != each.wantError {
				t.Fatalf("the refusal reads %q, want %q", answer.Error, each.wantError)
			}
			if each.wantStatus == http.StatusOK && answer.State != sessionStateStopped {
				t.Fatalf("the accepted send answers state %q, want stopped: %s", answer.State, answer.raw)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestConnectedOnlyRefusesAStoppedTargetAndStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)

	const cleanlyStopped = "ses_switch_stopped"
	rig.register(t, cleanlyStopped, nil)
	rig.stop(t, cleanlyStopped)
	subject := contracts.LegacyAgentSubject(cleanlyStopped)
	if held := rig.storedOn(t, subject); held != 0 {
		t.Fatalf("the stream already holds %d messages on %s", held, subject)
	}
	refused := rig.send(t, cleanlyStopped, map[string]any{"connected_only": true})
	if refused.status != http.StatusConflict {
		t.Fatalf("a connected_only send to the stopped %s: status %d, body %s; want 409", cleanlyStopped, refused.status, refused.raw)
	}
	if refused.raw != `{"error":"the session is stopped"}`+"\n" {
		t.Fatalf("the 409 reads %q, want {\"error\":\"the session is stopped\"}", refused.raw)
	}
	if held := rig.storedOn(t, subject); held != 0 {
		t.Fatalf("the refused send stored %d messages on %s, want none", held, subject)
	}
	if stored := rig.send(t, cleanlyStopped, nil); stored.status != http.StatusOK || stored.State != sessionStateStopped {
		t.Fatalf("the same send to %s without the flag: status %d, body %s; want 200 stopped", cleanlyStopped, stored.status, stored.raw)
	}
	if held := rig.storedOn(t, subject); held != 1 {
		t.Fatalf("the stream holds %d messages on %s after the send without the flag, want 1", held, subject)
	}

	const unheld = "ses_switch_unheld"
	rig.register(t, unheld, nil)
	unheldSubject := contracts.LegacyAgentSubject(unheld)
	for _, age := range []struct {
		name    string
		advance time.Duration
	}{
		{"live by its age", 0},
		{"past the live window", session.LiveWindow + time.Minute},
	} {
		rig.harness.sessionClock.Advance(age.advance)
		refused := rig.send(t, unheld, map[string]any{"connected_only": true})
		if refused.status != http.StatusConflict || refused.raw != `{"error":"the session is stopped"}`+"\n" {
			t.Fatalf("a connected_only send to an entry that stands %s with nothing on its relay subject: status %d, body %s; want 409 {\"error\":\"the session is stopped\"}",
				age.name, refused.status, refused.raw)
		}
		if held := rig.storedOn(t, unheldSubject); held != 0 {
			t.Fatalf("the refused send to an entry that stands %s stored %d messages on %s, want none", age.name, held, unheldSubject)
		}
	}
	stored := rig.send(t, unheld, nil)
	stored.requireAnswer(t, "the same send to the standing entry without the flag", "", session.Unresponsive)
	if held := rig.storedOn(t, unheldSubject); held != 1 {
		t.Fatalf("the stream holds %d messages on %s after the send without the flag, want 1", held, unheldSubject)
	}

	const live = "ses_switch_connected"
	plugin := startSessionStandIn(t, rig.url, live, answerDone)
	rig.register(t, live, deliveryModes(nil))
	answer := rig.send(t, live, map[string]any{"connected_only": true})
	answer.requireAnswer(t, "a connected_only send to a connected session", sessionStateConnected, session.Live)
	if probed := plugin.probed.Load(); probed != 1 {
		t.Fatalf("the plugin was probed %d times, want once", probed)
	}
}

func awaitWake(t *testing.T, wakes *natsgo.Subscription, kind, name string) {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		msg, err := wakes.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("no %s wake report named %s: %v", kind, name, err)
		}
		report := wakeReportIn(t, msg)
		if wakeNamed(report, kind, name) {
			return
		}
		requireNotForbidden(t, wakes, report)
	}
}

func awaitNoWakeInFlight(t *testing.T, reporter *wakeReporter) {
	t.Helper()
	testwait.Until(t, "the wake reporter to hold no report in flight", func() (int, bool) {
		inFlight := len(reporter.slots)
		return inFlight, inFlight == 0
	})
}

func requireNoWake(t *testing.T, reporter *wakeReporter, wakes *natsgo.Subscription, kind, name string) {
	t.Helper()
	forbidWake(t, wakes, kind, name)
	awaitNoWakeInFlight(t, reporter)
	marker, eventID := "ses_wake_marker_"+id.New(), id.New()
	item, ok := wakeReportEnvelope(logging.NewWithWriter("test", io.Discard), wakeReport{Kind: wakeKindAgent, Session: marker, At: contracts.NowMillis()}, eventID, "legion.wake."+eventID)
	if !ok {
		t.Fatalf("build the marker wake report naming %s", marker)
	}
	if err := reporter.client.PublishWithin(testwait.Context(t), item); err != nil {
		t.Fatalf("publish the marker wake report naming %s: %v", marker, err)
	}
	awaitWake(t, wakes, wakeKindAgent, marker)
}

type wakeTarget struct{ kind, name string }

var forbiddenWakes = struct {
	sync.Mutex
	on map[*natsgo.Subscription][]wakeTarget
}{on: map[*natsgo.Subscription][]wakeTarget{}}

func forbidWake(t *testing.T, wakes *natsgo.Subscription, kind, name string) {
	t.Helper()
	target := wakeTarget{kind, name}
	forbiddenWakes.Lock()
	defer forbiddenWakes.Unlock()
	if slices.Contains(forbiddenWakes.on[wakes], target) {
		return
	}
	forbiddenWakes.on[wakes] = append(forbiddenWakes.on[wakes], target)
	t.Cleanup(func() {
		forbiddenWakes.Lock()
		defer forbiddenWakes.Unlock()
		left := slices.DeleteFunc(forbiddenWakes.on[wakes], func(each wakeTarget) bool { return each == target })
		if len(left) == 0 {
			delete(forbiddenWakes.on, wakes)
			return
		}
		forbiddenWakes.on[wakes] = left
	})
}

func requireNotForbidden(t *testing.T, wakes *natsgo.Subscription, report wakeReport) {
	t.Helper()
	forbiddenWakes.Lock()
	forbidden := slices.Clone(forbiddenWakes.on[wakes])
	forbiddenWakes.Unlock()
	for _, each := range forbidden {
		if wakeNamed(report, each.kind, each.name) {
			t.Fatalf("a %s wake report named %s, want none", each.kind, each.name)
		}
	}
}

func wakeReportIn(t *testing.T, msg *natsgo.Msg) wakeReport {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		t.Fatalf("decode a wake report: %v", err)
	}
	var report wakeReport
	if err := json.Unmarshal([]byte(item.Payload), &report); err != nil {
		t.Fatalf("decode a wake report's payload %s: %v", item.Payload, err)
	}
	return report
}

func wakeNamed(report wakeReport, kind, name string) bool {
	if report.Kind != kind {
		return false
	}
	switch kind {
	case wakeKindAgent, wakeKindFollowed:
		return report.Session == name
	case wakeKindRole:
		return report.Role == name
	case wakeKindReady:
		return name == ""
	}
	return false
}

func newRigWakeReporter(t *testing.T, url string) *wakeReporter {
	t.Helper()
	held := heldToTheGiveUp(t)
	client, err := bus.Connect([]string{url}, answeredRequests(t), bus.WithPublishAcknowledgementClock(held))
	if err != nil {
		t.Fatalf("connect the wake reporter's client: %v", err)
	}
	t.Cleanup(client.Close)
	lifetime, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	reporter := newWakeReporter(lifetime, client)
	reporter.clock = held
	return reporter
}

func TestASendRaisesTheWakeWhereTheEntryIsGoneAndNotWhereItStands(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	rig.deps.clock = heldToTheGiveUp(t)
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	wakes, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake subscription: %v", err)
	}

	const unheld = "ses_wake_entry_unheld"
	rig.register(t, unheld, nil)
	entry := rig.entry(t, unheld)
	standing := rig.send(t, unheld, nil)
	standing.requireAnswer(t, "a send to an entry nothing holds the relay subject of", "", session.Unresponsive)
	if standing.LastSeen != entry.UpdatedAt {
		t.Fatalf("the standing entry's answer's last_seen = %d, want the entry's %d: %s", standing.LastSeen, entry.UpdatedAt, standing.raw)
	}
	forbidWake(t, wakes, wakeKindAgent, unheld)

	const cleanlyStopped = "ses_wake_clean_stop"
	rig.register(t, cleanlyStopped, nil)
	rig.clock.Advance(time.Minute)
	rig.stop(t, cleanlyStopped)
	record := rig.record(t, cleanlyStopped)
	stopped := rig.send(t, cleanlyStopped, nil)
	stopped.requireAnswer(t, "a send to a session that stopped cleanly", sessionStateStopped, session.Gone)
	if stopped.LastSeen != record.LastSeen {
		t.Fatalf("the stopped answer's last_seen = %d, want the record's %d: %s", stopped.LastSeen, record.LastSeen, stopped.raw)
	}
	awaitWake(t, wakes, wakeKindAgent, cleanlyStopped)

	const pastHorizon = "ses_wake_past_horizon"
	storeSessionHeartbeat(t, rig.harness.client, pastHorizon, rig.harness.sessionClock.Now().Add(-(session.GoneHorizon + time.Minute)))
	if err := rig.known.RecordWithin(testwait.Context(t), session.KnownSession{SessionID: pastHorizon, Title: "a session past its horizon"}, nil); err != nil {
		t.Fatalf("record %s: %v", pastHorizon, err)
	}
	horizonRecord := rig.record(t, pastHorizon)
	horizonEntry := rig.entry(t, pastHorizon)
	gone := rig.send(t, pastHorizon, nil)
	gone.requireAnswer(t, "a send to an entry past the gone horizon with a record", sessionStateStopped, session.Gone)
	if gone.LastSeen != horizonEntry.UpdatedAt {
		t.Fatalf("the past-horizon answer's last_seen = %d, want the entry's last heartbeat %d, not the record's %d: %s", gone.LastSeen, horizonEntry.UpdatedAt, horizonRecord.LastSeen, gone.raw)
	}
	awaitWake(t, wakes, wakeKindAgent, pastHorizon)

	requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, unheld)
}

func TestAHundredSendsToAStoppedSessionSendNoJetStreamAPIRequest(t *testing.T) {
	t.Parallel()
	rig := newQuietKnownSessionRigWith(t,
		[]bus.ConnectOption{startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))},
		[]bus.ConnectOption{bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))})
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.consumers.clock = heldToTheGiveUp(t)
	const gone = "ses_stopped_api_free"
	rig.register(t, gone, nil)
	rig.stop(t, gone)
	rig.awaitNoConsumer(t, gone)
	if warm := rig.send(t, gone, nil); warm.status != http.StatusOK || warm.State != sessionStateStopped {
		t.Fatalf("the warming send: status %d, body %s; want 200 stopped", warm.status, warm.raw)
	}

	watch := watchJetStreamAPI(t, rig.url, rig.harness.client.Conn, "$JS.API.CONSUMER.>", "$JS.API.STREAM.INFO.>")
	answers := make([]<-chan *httptest.ResponseRecorder, 100)
	for i := range answers {
		answers[i] = rig.sendInBackground(t, gone, map[string]any{"idempotency_key": "stopped-api-free-" + strconv.Itoa(i)})
	}
	for i, answered := range answers {
		if answer := readSendAnswer(t, testwait.Receive(t, "send "+strconv.Itoa(i)+" to answer", answered)); answer.status != http.StatusOK || answer.State != sessionStateStopped {
			t.Fatalf("send %d: status %d, body %s; want 200 stopped", i, answer.status, answer.raw)
		}
	}

	if calls := watch.callsBeforeControl(t, rig.harness.client.JS()); len(calls) > 0 {
		t.Fatalf("100 sends sent %d JetStream API requests: %v", len(calls), calls)
	}
}

func TestTheRegistryRouteAnswersAStoppedSessionOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	const gone = "ses_registry_stopped"
	rig.register(t, gone, map[string]any{
		"title":        "the stopped one",
		"capabilities": []string{"aside", "btw"},
		"topics":       []string{"notifications.team.registry-state"},
	})
	stored := rig.record(t, gone)
	rig.stop(t, gone)

	for _, query := range []string{"", "?include=unresponsive"} {
		if plain := rig.registryRoute(t, gone, query); plain.Code != http.StatusNotFound {
			t.Fatalf("GET /v1/registry/%s%s: status %d, body %s; want 404", gone, query, plain.Code, plain.Body.String())
		}
	}

	for _, query := range []string{"?include=unresponsive,stopped", "?include=stopped"} {
		t.Run(query, func(t *testing.T) {
			answer := rig.registryRoute(t, gone, query)
			if answer.Code != http.StatusOK {
				t.Fatalf("GET /v1/registry/%s%s: status %d, body %s; want 200", gone, query, answer.Code, answer.Body.String())
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(answer.Body.Bytes(), &raw); err != nil {
				t.Fatalf("decode %s: %v", answer.Body.String(), err)
			}
			for _, key := range []string{"port", "host"} {
				if value, carried := raw[key]; carried {
					t.Fatalf("the stopped answer carries %s: %s; want the key left out entirely: %s",
						key, value, answer.Body.String())
				}
			}
			var info listenerwire.StoppedSessionInfo
			if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil {
				t.Fatalf("decode %s: %v", answer.Body.String(), err)
			}
			want := listenerwire.StoppedSessionInfo{
				SessionID:    gone,
				State:        sessionStateStopped,
				LastSeen:     stored.LastSeen,
				Title:        "the stopped one",
				Capabilities: []string{"aside", "btw"},
				Topics:       stored.Topics,
				FromRecord:   true,
			}
			if !reflect.DeepEqual(info, want) {
				t.Fatalf("the stopped answer is %+v, want %+v: %s", info, want, answer.Body.String())
			}
		})
	}

	const standing = "ses_registry_standing"
	rig.register(t, standing, nil)
	standingEntry := rig.entry(t, standing)
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Minute)
	if plain := rig.registryRoute(t, standing, ""); plain.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/registry/%s: status %d, body %s; want 404", standing, plain.Code, plain.Body.String())
	}
	for _, query := range []string{"?include=stopped", "?include=unresponsive,stopped"} {
		answer := rig.registryRoute(t, standing, query)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET /v1/registry/%s%s: status %d, body %s; want 200", standing, query, answer.Code, answer.Body.String())
		}
		var info listenerwire.SessionInfo
		if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if info.SessionID != standing || info.State != session.Unresponsive || info.LastSeen != standingEntry.UpdatedAt || info.MachineID == "" {
			t.Fatalf("GET /v1/registry/%s%s answers %s, want its entry's body with state unresponsive and last_seen %d",
				standing, query, answer.Body.String(), standingEntry.UpdatedAt)
		}
	}

	const live = "ses_registry_live"
	rig.register(t, live, nil)
	plainLive := rig.registryRoute(t, live, "?include=unresponsive")
	if plainLive.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s?include=unresponsive: status %d, body %s; want 200", live, plainLive.Code, plainLive.Body.String())
	}
	askedLive := rig.registryRoute(t, live, "?include=unresponsive,stopped")
	if askedLive.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s?include=unresponsive,stopped: status %d, body %s; want 200", live, askedLive.Code, askedLive.Body.String())
	}
	var plainInfo, liveInfo listenerwire.SessionInfo
	if err := json.Unmarshal(plainLive.Body.Bytes(), &plainInfo); err != nil {
		t.Fatalf("decode %s: %v", plainLive.Body.String(), err)
	}
	if err := json.Unmarshal(askedLive.Body.Bytes(), &liveInfo); err != nil {
		t.Fatalf("decode %s: %v", askedLive.Body.String(), err)
	}
	if liveInfo.State != session.Live || !reflect.DeepEqual(plainInfo, liveInfo) {
		t.Fatalf("a live session asked with stopped in the list answers %+v, want its ordinary live body %+v",
			liveInfo, plainInfo)
	}

	unknown := rig.registryRoute(t, "ses_registry_unknown", "?include=unresponsive,stopped")
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/registry/ses_registry_unknown?include=unresponsive,stopped: status %d, body %s; want 404",
			unknown.Code, unknown.Body.String())
	}
	kv, opened := rig.known.Bucket()
	if !opened {
		t.Fatal("the known-session bucket is not open")
	}
	forged := `{"v":1,"c":0,"last_seen":` + strconv.FormatInt(stored.LastSeen, 10) + `,"topics":["notifications.team.registry-state"]}`
	for _, key := range []string{"census.clock", "census.s." + strings.Repeat("a", 64)} {
		if _, err := kv.PutWithin(t.Context(), key, []byte(forged)); err != nil {
			t.Fatal(err)
		}
		if observed, err := rig.known.Observe(t.Context(), untilGiveUp(t)); err != nil || !observed.CaughtUp {
			t.Fatalf("the known-session watcher did not deliver the census value: %+v, %v", observed, err)
		}
		if answer := rig.registryRoute(t, key, "?include=unresponsive,stopped"); answer.Code != http.StatusNotFound {
			t.Fatalf("a census key read as a stopped session: status %d, body %s", answer.Code, answer.Body.String())
		}
	}
}
