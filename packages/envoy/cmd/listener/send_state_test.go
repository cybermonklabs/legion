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

// sendStateSender is the session every send below names as its source, so no answer here turns on
// the sender's own record.
const sendStateSender = "ses_state_sender"

// knownSessionRig is a listener's /v1 routes over one NATS server with a session-consumer
// connection of its own (sessionConsumerRig), so a registration gets the consumer every
// registration needs, and with the known-session store open, as main wires the routes with every
// store open. clock is what that store stamps each record with and reads its 30-day retention and
// its refresh age against; a test moves it. The store's own goroutines read it too - its sweeper's
// marker pass, every kvchunk.MarkerGrace until the store stops - so it is a listenerClock, moved
// under a lock.
type knownSessionRig struct {
	*sessionConsumerRig
	known *session.KnownSessions
	url   string
	clock *listenerClock
}

// newKnownSessionRig is the rig on the test's account of the shared server, with options on the
// listener's client, whose JetStream requests wait to the shared give-up (answeredRequests) unless
// options set a wait of their own.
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

// newKnownSessionRigOn is newKnownSessionRig over a listener connected to a server the test chose,
// one whose grant it set among them. Its session registry (through newListenerDeliveryHarnessOn)
// and known-session store (openKnownSessionsOn's session.WithKnownSessionServeWait) take the time
// left to the shared give-up, so no call its rows need answered ends at 10 s.
func newKnownSessionRigOn(t *testing.T, client *bus.Client, url string) *knownSessionRig {
	t.Helper()
	return newKnownSessionRigWith(t, client, url, nil)
}

// newKnownSessionRigWith is newKnownSessionRigOn with deliveryOptions on the rig's
// session-consumer connection (newSessionConsumerRigOnHarness), such as the bound on an
// acknowledgement of the resume record a stop's consumer delete writes over it
// (bus.SessionConsumers.Delete), and stores on the Open of its interest and role claim registry
// (newListenerDeliveryHarnessWith).
func newKnownSessionRigWith(t *testing.T, client *bus.Client, url string, deliveryOptions []bus.ConnectOption, stores ...store.OpenOption) *knownSessionRig {
	t.Helper()
	rig := &knownSessionRig{sessionConsumerRig: newSessionConsumerRigOnHarness(t, newListenerDeliveryHarnessWith(t, client, stores), url, url, nil, deliveryOptions), url: url, clock: &listenerClock{now: time.Now()}}
	rig.known = openKnownSessionsOn(t, client.Conn, rig.clock.Now)
	// The routes read the deps they were built over at each request, so the store set here is the
	// one every route below answers from. The confirmation record is the publish route's own, as
	// main wires it, for a role send.
	rig.deps.known = rig.known
	rig.deps.confirmed = newConfirmedRecord(t)
	return rig
}

// backgroundReadsHeld is how long a quiet rig's listener connection sends nothing of its own
// (newQuietKnownSessionRig): longer than any run of a row, which every target that runs the package
// bounds by its deadline (1800 s at most, that of //packages/envoy/cmd/listener:listener_test).
const backgroundReadsHeld = time.Hour

// newQuietKnownSessionRig is newKnownSessionRig on a listener connection that, once the rig is
// built, sends no request of its own within backgroundReadsHeld, so a row that counts what the
// connection sends (jetStreamAPIProbe) counts its route's requests alone, however long its window
// lasts. In production these reads come every few seconds, and a window longer than that, as a
// loaded machine makes 100 requests take, would count them against the route:
//
//   - each cache watcher on the connection (the interest registry's, its role claims', the session
//     registry's and the known-session store's) reads its bucket's stream every 2 s. Each is
//     replaced by one that reads the same bucket into the same cache (replaceWatcher) and arms its
//     stream probe backgroundReadsHeld after each read (kvwatch.WithStreamProbeInterval), which
//     spaces by as much the reads the gate on delivered records may send; the completed read's own
//     check is its last. The role claim watcher's scheduled read of its bucket, a minute after each
//     read, is left out.
//   - the bus client reads the event stream's info every 30 s (its keeper) and every 60 s (its read
//     of the deployed subjects), which bus.WithKeepInterval and bus.WithStreamSubjectsRefresh hold
//     off.
//
// Production's intervals are unchanged. One request no rig can hold: nats.go re-creates a
// watcher's ordered consumer (a CONSUMER.CREATE) when neither a record nor a heartbeat reached it
// for 10 s (kvwatch's streamConfirmMaxAge says when), which a client stalled that long sends and
// a row then names. The rig waits until every copy can be served, as the listener's start does,
// before any route reads a store. options are added to the listener connection's own, and its
// JetStream requests wait to the shared give-up and its own bounds are held (heldClient), unless
// options set their own.
func newQuietKnownSessionRig(t *testing.T, options ...bus.ConnectOption) *knownSessionRig {
	t.Helper()
	return newQuietKnownSessionRigWith(t, options, nil)
}

// newQuietKnownSessionRigWith is newQuietKnownSessionRig with deliveryOptions on the rig's
// session-consumer connection (newKnownSessionRigWith).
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

// openKnownSessionsOn opens the known-session store on conn with clock, and waits until it answers
// (session.KnownSessions.Opened): its bucket open and its first read of the bucket whole. main's
// start waits for that read only where its first open of the bucket succeeded. A row waits for the
// open as well: under load the first open can give up on its own bound and leave a store that opens
// the bucket on a later attempt of its own, and a session the row registers before then is
// recorded with no principal, so the handover gate refuses every claim that names it. The store's
// open and each call of the store wait to the shared give-up (session.WithKnownSessionOpenWait and
// session.WithKnownSessionServeWait, each untilGiveUp(t)), in place of its 2 s and its own serve
// wait of 10 s, margins a loaded runner can pass. options are added after the store's own, so an
// option of the caller's wins over them. conn is marked as a fixture's (bustest.Fixture), so the
// store creates the bucket it finds missing.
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

// register runs one registration of sessionID through the rig's own /v1 routes, as a plugin in
// consumer mode sends it: that writes the interest row, the session entry with consumer delivery,
// the session's consumer and the known-session record. fields overrides or adds to the
// registration's defaults, "capabilities", "topics" and "delivery" among them.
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

// deliveryModes is fields with the capabilities of a session whose conversation takes messages:
// the three delivery modes a plugin advertises once something writes into its conversation. A
// probed session that advertises none answers a plain send no_receiver (sendHandler), so a test
// that wants connected registers these.
func deliveryModes(fields map[string]any) map[string]any {
	registration := map[string]any{"capabilities": []string{"aside", "btw", "steer"}}
	maps.Copy(registration, fields)
	return registration
}

// stop ends sessionID the way a session that shuts down cleanly does, through the real route: its
// session entry goes, its consumer after it, and its known-session record stays, moved to the
// store's clock. The route answers before its delete of the consumer ends (deleteAfterAnswer runs
// it off the handler's goroutine), so stop waits for that delete within the shared give-up: the
// delete reads the session registry (deleteConsumer, repairRegistered), and a row that faults or
// swaps the registry's reads after the stop must not meet that read. A rig with no session
// consumers starts no delete.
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

// record is sessionID's known-session record, which must be there.
func (rig *knownSessionRig) record(t *testing.T, sessionID string) session.KnownSession {
	t.Helper()
	stored, known := rig.known.Get(sessionID)
	if !known {
		t.Fatalf("the known-session store holds no record of %s", sessionID)
	}
	return stored
}

// sendAnswer is one send's answer as these tests read it: the status, the raw body (what an older
// client's keys are asserted on), the fields the send answers - state and last_seen beside
// recipient and recipient_state - and how long the route took, which is what the probe's bound
// is asserted on.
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

// sendRequest is one send of a message to target, as a listener's /v1 routes take it. fields
// overrides or adds to the request's defaults, "connected_only" and "payload" among them.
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

// readSendAnswer decodes the answer a send's route wrote.
func readSendAnswer(t *testing.T, recorder *httptest.ResponseRecorder) sendAnswer {
	t.Helper()
	answer := sendAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the send answer %s: %v", answer.raw, err)
	}
	return answer
}

// sendThroughRoutes sends one message to target through a listener's own /v1 routes
// (sendRequest), and times the route (sendAnswer.elapsed).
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

// sendInBackground sends one message to target through the rig's routes on a goroutine of its
// own, and answers the channel its recorder arrives on once the route has answered.
func (rig *knownSessionRig) sendInBackground(t *testing.T, target string, fields map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return serveInBackground(rig.mux, sendRequest(t, target, fields))
}

// serveInBackground serves request through handler on a goroutine of its own, and answers the
// channel its recorder arrives on once the handler has answered.
func serveInBackground(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	return answered
}

// stillClock puts the rig's routes on a fake clock the row never moves (listenerDeps.clock), and
// a registration's consumer calls with them (sessionDelivery.clock), so no bound the routes arm
// on it - the probe's second, the sender stamp's, the send's budget, a registration's consumer
// calls' - can end: a send answered on it (sendOnStillClock) is answered by no wait of the route's
// own. It is called before the row's first request.
func (rig *knownSessionRig) stillClock() *clocktest.Fake {
	fake := clocktest.New(time.Now())
	rig.deps.clock = fake
	rig.deps.consumers.clock = fake
	return fake
}

// sendOnStillClock sends one message to target with the rig on its still clock (stillClock) and
// waits for the answer through the shared wait, so a route that waited on a bound of its own is
// named by that wait rather than read as slow.
func (rig *knownSessionRig) sendOnStillClock(t *testing.T, target string, fields map[string]any) sendAnswer {
	t.Helper()
	return readSendAnswer(t, testwait.Receive(t, "the send to "+target+" to answer with the routes' clock unmoved",
		rig.sendInBackground(t, target, fields)))
}

// requireAnswer fails the test unless answer is a 200 carrying state and recipientState.
func (a sendAnswer) requireAnswer(t *testing.T, what, state string, recipientState session.State) {
	t.Helper()
	if a.status != http.StatusOK || a.State != state || a.RecipientState != string(recipientState) {
		t.Fatalf("%s: status %d, body %s; want 200 state %s recipient_state %s",
			what, a.status, a.raw, state, recipientState)
	}
}

// registryRoute reads GET /v1/registry/<session_id>, with query appended as it stands ("" for no
// selector at all).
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

// storedOn is how many messages the stream holds on subject.
func (rig *knownSessionRig) storedOn(t *testing.T, subject string) uint64 {
	t.Helper()
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

// secondListenerBinary is the listener binary startSecondListener runs: this tree's, built once
// per test binary through cmdtest.BuildCommand's cache with only
// -ldflags "-X main.storeRequestWaitBuild=<processStoreRequestWait>", so its spent-proof bucket,
// session registry, known-session store, interest and role claim registry and Legion agent
// registry store wait past every guard that runs these rows rather than ending at 10 s while the
// row waits for it healthy.
func secondListenerBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", "-X main.storeRequestWaitBuild=" + processStoreRequestWait.String()},
	})
}

// startSecondListener starts a second listener binary (secondListenerBinary) on the server uri
// names, as machine another-machine, and waits until it reports healthy: it holds every
// subscription a listener holds - its role lane, its relay reply inbox, its durable and its wake
// reports - so a probe that any of them answered would read connected for a session nothing of
// which subscribes its relay subject. env is added to its environment.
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

// awaitNoRelaySubscriber waits until the server uri names holds no subscription on sessionID's
// relay subject, read from the server's own list of subscriptions (testnats.AwaitNoSubscription),
// so a probe of the subject is answered no-responders from then on. A closed client connection
// leaves its subscriptions for the moment the server reads the close, so a test that closed one
// waits for this rather than for a fixed time.
func awaitNoRelaySubscriber(t *testing.T, uri, sessionID string) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	testnats.AwaitNoSubscription(t, conn, bus.DeliverSubject(sessionID))
}

// Serial (listenerTestParallelism): it holds a wall-clock bound within a second or two of what it
// waits for: a send answered inside 1.5 s once the connection's close is seen.
//
// A session whose NATS connection closed with its entry still in place is not stopped: an entry
// within the gone horizon stands for a session that may only be stalled. The send answers
// recipient_state unresponsive, though the entry's age reads live, and no state, inside a second
// and a half of the request, with last_seen its entry's: the probe wins over age.
//
// A second listener runs on the same server throughout, holding every subscription a listener
// holds, and the first send is the negative control: the same route, the same session and the
// same entry, with the plugin still subscribed, reads connected - so the answer below can only
// come from the closed connection. The plugin's connection runs through a proxy, whose cut closes
// it as a network that ends it does.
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

// Serial (listenerTestParallelism): it holds a wall-clock bound within a second or two of what it
// waits for: a send answered inside 1.5 s with no probe.
//
// A listener whose NATS user may not publish the probe answers connected, at once, and logs why.
// The denial is the server's own - the user may publish every subject but the relay subjects - so
// the probe comes back as bus.ErrPublishDenied from internal/bus's own detection and not from an
// error a seam injected. A listener that cannot ask must not call every session of its deployment
// stopped.
//
// The negative control is the plugin subscribed to its relay subject throughout: it is never
// probed, because the publish never leaves this listener, so connected here is the denial's
// answer and not a reply's.
//
//nolint:paralleltest // it requires the send whose probe the server denies to answer within 1.5 s, half a second past the probe's 1 s connectionProbeTimeout.
func TestASendAnswersConnectedWhenTheListenerMayNotProbe(t *testing.T) {
	_, uri := testnats.StartConfig(t, listenerGrant(bus.DeliverSubjectPrefix+">"), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	// The routes are put back on the real clock, which the rig holds: the row measures the probe's 1 s on it, and the route's budget,
	// the record's write and the holder reads stay margins in this row. The listener client's own timers and its bound on an acknowledgement are
	// held to the give-up (heldToTheGiveUp), so no bucket call or publish the row needs answered ends
	// at a bound of the bus's on the machine's clock.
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

// An entry that records no consumer delivery - one a listener older than consumer delivery wrote,
// here written straight into the bucket - is not probed, and reads connected while it stands.
// Nothing subscribes its relay subject, so a probe would have read it unresponsive. The negative
// control is the same session registered in consumer mode, its entry now recording consumer
// delivery, with still nothing on its relay subject: that one is probed, and reads unresponsive
// with no state, though its entry's age reads live.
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

// Serial (listenerTestParallelism): it holds a wall-clock bound within a second or two of what it
// waits for: an answer after the probe's 1 s of silence and inside the route's 3.5 s budget.
//
// A subscriber on the session's relay subject that never answers reads connected, after the
// probe's second of silence and inside the send's budget. The subscriber heard the probe as the
// probe is sent: the one header Envoy-Probe: 1, none of a relay frame's headers - which would have
// it decode as a frame and move the session's resume point - and no body.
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
	// The send probed on the listener's connection before it answered, so a marker that
	// connection publishes on the relay subject now reaches the subscriber after every probe the
	// send made: one connection's messages reach a subscriber in the order it sent them. The
	// subscriber hears the one probe, then the marker.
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

// A send to a session neither store knows is the 404 naming the id: Dispatch classifies a
// delivery failure on that prefix. A known-session record older than the 30-day retention is no
// record at all, so a session the store has aged out is that same 404 and not a stopped answer
// with a month-old last_seen.
func TestASendToASessionNeitherStoreKnowsIsTheNotFound(t *testing.T) {
	t.Parallel()
	// The listener client's own timers, its bound on an acknowledgement and the routes are held to
	// the give-up (heldToTheGiveUp), so no answer the row reads ends at a bound on the machine's clock.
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

	// The negative control for the aged-out case: while the record is young the same send is the
	// 200 that proves the rig can answer stopped at all.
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

// A send to a session with no entry is judged by the capabilities its known-session record
// carries, which are the ones that session last registered with: a mode the record advertises is
// stored, one it does not is the 403 this route answers a live session that will not take the
// mode. A record carrying no capabilities at all - a plugin that declared none - is not a session
// that advertises nothing, so its send is accepted and the mode is left to the session to judge
// when it runs again.
func TestASendToAStoppedSessionIsJudgedByItsRecordsCapabilities(t *testing.T) {
	t.Parallel()
	// The listener client's own timers, its bound on an acknowledgement and the routes are held to
	// the give-up (heldToTheGiveUp), so no answer the row reads ends at a bound on the machine's clock.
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

// connected_only is the flag Dispatch sets on every send of a model or thinking switch, and of a
// message whose agents-route request set it: applied at an unknown later time such a switch is
// worse than none, so a target that is not connected now is answered 409 and nothing is stored for
// it, whichever way it is not: one with no entry within the gone horizon whose probe meets no
// responders, here one that stopped cleanly and left only its record, and one whose entry stands
// and whose probe meets no responders, live by its age or past the live window. The second is
// never stopped: the same send without the flag is the 200 that names it unresponsive with no
// state, and stores. A connected target is the ordinary 200, and a send with the flag absent
// stores for a stopped target.
func TestConnectedOnlyRefusesAStoppedTargetAndStoresNothing(t *testing.T) {
	t.Parallel()
	// The listener client's own timers, its bound on an acknowledgement and the routes are held to
	// the give-up (heldToTheGiveUp), so no answer the row reads ends at a bound on the machine's clock.
	// The probe's bound (connectionProbeTimeout) among them: the probe of the target nothing holds the
	// relay subject of reads the no-responders answer however late it comes, where a probe whose
	// bound ended first would read connected.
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
	// The negative control: the same session, the same route, the flag left off. It stores,
	// so the 409 above is the flag's doing and not the rig's.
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

// awaitWake waits on wakes for the wake report of kind naming name (wakeNamed), skipping every
// other report but one a check of the running test forbade on wakes (forbidWake), on which it
// fails. It reads through the shared wait (testwait.Context), and fails naming the report it
// waited for when none has arrived by the time that wait gives up.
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

// awaitNoWakeInFlight waits until reporter holds no wake report in flight. A route raises its
// report (wakeReporter.report) before it answers, taking one of reporter's slots, and the report
// gives the slot back once its publish has returned, so after this wait every report raised so
// far has gone out, unless its publish gave up: on a bus that answers, none does.
func awaitNoWakeInFlight(t *testing.T, reporter *wakeReporter) {
	t.Helper()
	testwait.Until(t, "the wake reporter to hold no report in flight", func() (int, bool) {
		inFlight := len(reporter.slots)
		return inFlight, inFlight == 0
	})
}

// requireNoWake forbids a report of kind naming name on wakes for the rest of the test
// (forbidWake), and proves that none was raised so far by a later action rather than by a quiet
// window. Once reporter holds no report in flight (awaitNoWakeInFlight), it publishes an agent
// wake report naming a session of its own on bus.LegionWakeTopic over reporter's own client, and
// reads wakes up to that marker, failing on a forbidden report before it: every report reporter
// published went out before the marker on the same connection, and the server hands a subscriber
// one connection's messages in the order that connection sent them. A report the code under test
// stores inline on that client - an agent delivery's (storeAgentWake), stored before its handler
// returns - went out before the marker too, so a row whose code raises its reports through no
// wakeReporter passes one over the client they go out on, which holds none in flight. The
// forbiddance makes every later read of wakes in the test, the awaitWake of a control's report
// among them, fail on that report rather than skip it.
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

// wakeTarget is a wake report's kind and the name it carries in the field that kind names
// (wakeNamed).
type wakeTarget struct{ kind, name string }

// forbiddenWakes is, for each wake subscription, the reports the running tests forbade on it.
var forbiddenWakes = struct {
	sync.Mutex
	on map[*natsgo.Subscription][]wakeTarget
}{on: map[*natsgo.Subscription][]wakeTarget{}}

// forbidWake makes a report of kind naming name on wakes fail every later read of wakes by
// awaitWake and requireNoWake until t ends: a subtest's forbiddance ends with the subtest, though
// its rig's subscription outlives it.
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

// requireNotForbidden fails the test when report is one a check forbade on wakes (forbidWake).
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

// wakeReportIn is the wake report msg carries.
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

// wakeNamed reports whether report is of kind and names name in the field that kind names: the
// session of an agent or followed-topic wake, and the role of a role wake. A listener_ready report
// names no one, so it is named by the empty name alone, and a report of any other kind names
// nothing.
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

// newRigWakeReporter is the wake reporter a rig's routes raise their reports through
// (listenerDeps.wakes), over a client of its own: a second connection, as the rig listener's user,
// to the server url names. It is a plain client (bus.Connect), which reads the deployed stream's
// subjects and leaves the stream to the rig's own client, so no keeper of its own puts back what a
// row changed on the stream. Each report's budget, its attempts' bounds and the waits between them
// (publishWakeReport), and that client's bound on the stream's acknowledgement of each attempt
// (bus.WithPublishAcknowledgementClock), are held to the give-up on one clock (heldToTheGiveUp),
// so a report is one attempt that ends when the stream answers it, however late: the stream stores
// it once, and a row that reads it and then forbids another of the same name (awaitWake, then
// requireNoWake) reads no second copy of it. The rig's own client is its caller's, with the clocks
// its caller gives it: the rows of sender_limit_test.go and send_state_test.go hold its bound on
// the stream's acknowledgement (heldToTheGiveUp, or the reconnect row's own fake) and, all but
// the reconnect row, whose client must reconnect, its own timers (bus.WithClock); a rig built with
// neither keeps the bus's bounds. requireNoWake publishes its marker over the reporter's client,
// so the reports and the marker go out on one connection. The reporter's lifetime, and with it
// every report still in flight, ends with t. The client's JetStream requests wait to the shared
// give-up (answeredRequests).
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

// A send to a session with no entry within the gone horizon raises the wake report, on the 200
// stopped answer as on a 404, since a released Legion pod's sessions leave the session bucket with
// the pod and this send is the only sight of the message meant for them. Both ways of having no
// such entry are covered - a clean stop, and an entry past the gone horizon - and both answer
// state stopped, recipient_state gone and the record's last_seen. A session whose entry stands
// and whose probe met no responders raises none, as no lingering entry does, and answers
// recipient_state unresponsive, with no state and its entry's last_seen. The routes raise their
// reports through the rigs' reporter (newRigWakeReporter).
//
// The routes are held to the give-up (heldToTheGiveUp), so the probe's bound
// (connectionProbeTimeout) never ends on its own and the probe of the standing entry reads the
// no-responders answer however late it comes: a probe whose bound ended first would read
// connected. No other bound the routes arm on that clock needs to end for any answer here, the
// send route's budget (listenerSendRequestBudget) among them, so each answer is the route's own
// and no bound of the route's ends it. The listener client's own timers and its bound on an
// acknowledgement are held to the give-up too, so no bucket call, read or publish the routes make
// ends at a bound of the bus's on the machine's clock.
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
	// A report is published off the route's path, so one naming the standing session could
	// arrive among the controls' reports below: from here on it fails every read of wakes.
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

	// The waits above fail on a report naming the standing session that came before the
	// controls' reports; this proof reads the wake lane up to a marker published once no report
	// is in flight, so it fails on one raised at any time before it.
	requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, unheld)
}

// A send to a session that stopped cleanly answers from the caches it already holds and the bucket
// read a send to a missing entry makes. Over warm caches 100 of them, sent at once, send no
// JetStream API request on the consumer or stream-info subjects, and the probe of the API shows it
// is watching by seeing the one call the test makes itself (watchJetStreamAPI, which
// TestAHundredPublishesSendNoJetStreamAPIRequest uses too). The rig's connection sends nothing else
// in the window (newQuietKnownSessionRig), so what the probe counts is the send route's, however
// long the sends take.
func TestAHundredSendsToAStoppedSessionSendNoJetStreamAPIRequest(t *testing.T) {
	t.Parallel()
	// The listener client's own timers, its bound on an acknowledgement, the routes, the session
	// delivery's consumer calls and the session-consumer connection's bound on an acknowledgement
	// (the stop's resume record, bus.SessionConsumers.Delete) are held to the give-up
	// (heldToTheGiveUp), so no answer the row reads, and no consumer delete the stop starts, ends at
	// a bound on the machine's clock.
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
	// One send before the watch starts, so anything a first send would set up is already set up
	// and the window below holds the steady state.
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

// GET /v1/registry/<session_id> answers a stopped session only when its include list asks for
// one. Without stopped in the list the route answers the 404 for a session that stopped cleanly,
// and a live session's ordinary body, which is what the Agents page, issue_claim.go's holder
// liveness and every other reader of it read. With it, a stopped session is 200 with the record's
// own fields and no port and no host at all, a live session is its ordinary body, and a session
// neither store knows is still the 404. A session whose entry stands past the live window is never
// stopped: asked with stopped alone, it is its ordinary body with state unresponsive, as
// include=unresponsive answers it, and asked with neither, the 404.
func TestTheRegistryRouteAnswersAStoppedSessionOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	// The listener client's own timers, its bound on an acknowledgement and the routes are held to
	// the give-up (heldToTheGiveUp), so no answer the row reads ends at a bound on the machine's clock.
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
	// A value under a census key that would read as a stopped session were it decoded as a
	// known-session record: only the watcher's routing of census keys keeps it out of the lookup.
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

// Serial (listenerTestParallelism): it holds a wall-clock bound within a second or two of what it
// waits for: each read and send whose probe meets a silent subscriber answers after the probe's
// 1 s and inside the route's 3.5 s budget.
//
// A session with no entry within the gone horizon and a known-session record runs while a plugin
// of it answers the probe of its relay subject, and the send route, GET /v1/registry/<id> and GET
// /v1/sessions say so alike. A send to it answers state connected and recipient_state
// unresponsive with its record's last_seen, stores the message for it, hands nothing to its Legion
// daemon and raises no wake. The registry read asked with include=stopped or include=unresponsive
// answers it 200 with state unresponsive and the record's fields, and the list asked with
// include=unresponsive lists it so while the registry remembers its last heartbeat
// (session.LastSeenMemory), under the list's filters and its ids selector. Only a probe that meets
// silence or no responders reads it stopped, as before: a silent subscriber on the relay subject,
// as an operator's natstail on notifications.> is, and nothing on it are each the 200 stopped with
// its wake, or the hand-off where the session's daemon answers, the registry's stopped answer, the
// 404 of include=unresponsive and no row of the list.
//
//nolint:paralleltest // it requires the reads and sends whose probe meets a silent subscriber to answer after the probe's 1 s connectionProbeTimeout and inside the 3.5 s sendRequestBudget. The routes are put back on the real clock, which the rig holds: the row measures the probe's 1 s on it, and the route's budget, the record's write and the hand-off's reads stay margins in this row. The listener client's own timers and its bound on an acknowledgement are held to the give-up (heldToTheGiveUp), so no bucket call or publish the row needs answered ends at a bound of the bus's on the machine's clock.
func TestASessionWithNoEntryRunsWhileItsPluginAnswersTheProbe(t *testing.T) {
	rig := newKnownSessionRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	conn := testnats.Connect(t, rig.url)
	t.Cleanup(conn.Close)
	wakes, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake subscription: %v", err)
	}

	const (
		answered      = "ses_no_entry_answered"
		answeredAgent = "ses_no_entry_answered_agent"
		silent        = "ses_no_entry_silent"
		silentAgent   = "ses_no_entry_silent_agent"
		unheld        = "ses_no_entry_unheld"
	)
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(answeredAgent, "INFRA-301", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(silentAgent, "INFRA-302", "implementer"))
	all := []string{answered, answeredAgent, silent, silentAgent, unheld}
	for _, sessionID := range all {
		rig.register(t, sessionID, map[string]any{
			"title":        "no entry: " + sessionID,
			"capabilities": []string{"aside", "btw"},
			"topics":       []string{"notifications.team.no-entry"},
		})
	}
	// The clean stops move each record's last_seen past its last heartbeat, so an answer that
	// names the record's last_seen names the stop.
	rig.clock.Advance(time.Minute)
	records := map[string]session.KnownSession{}
	for _, sessionID := range all {
		rig.stop(t, sessionID)
		if rig.deps.sessions.LastSeen(sessionID) == 0 {
			t.Fatalf("the session registry remembers no last heartbeat of %s after its stop", sessionID)
		}
		records[sessionID] = rig.record(t, sessionID)
	}
	for _, sessionID := range []string{answered, answeredAgent} {
		startSessionStandIn(t, rig.url, sessionID, answerDone)
	}
	var silentStandIns []*sessionStandIn
	for _, sessionID := range []string{silent, silentAgent} {
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		standIn.silent.Store(true)
		silentStandIns = append(silentStandIns, standIn)
	}
	forbidWake(t, wakes, wakeKindAgent, answered)
	forbidWake(t, wakes, wakeKindAgent, answeredAgent)

	t.Run("GET /v1/registry/<id>", func(t *testing.T) {
		for _, each := range []struct {
			sessionID string
			stopped   string
			asked     int
		}{
			{answered, string(session.Unresponsive), http.StatusOK},
			{silent, sessionStateStopped, http.StatusNotFound},
			{unheld, sessionStateStopped, http.StatusNotFound},
		} {
			t.Run(each.sessionID, func(t *testing.T) {
				record := records[each.sessionID]
				answer := rig.registryRoute(t, each.sessionID, "?include=stopped")
				if answer.Code != http.StatusOK {
					t.Fatalf("GET /v1/registry/%s?include=stopped: status %d, body %s; want 200", each.sessionID, answer.Code, answer.Body.String())
				}
				var info listenerwire.StoppedSessionInfo
				if err := json.Unmarshal(answer.Body.Bytes(), &info); err != nil {
					t.Fatalf("decode %s: %v", answer.Body.String(), err)
				}
				want := listenerwire.StoppedSessionInfo{
					SessionID:    each.sessionID,
					State:        each.stopped,
					LastSeen:     record.LastSeen,
					Title:        "no entry: " + each.sessionID,
					Capabilities: []string{"aside", "btw"},
					Topics:       record.Topics,
				}
				if !reflect.DeepEqual(info, want) {
					t.Fatalf("GET /v1/registry/%s?include=stopped answers %+v, want %+v: %s", each.sessionID, info, want, answer.Body.String())
				}
				asked := rig.registryRoute(t, each.sessionID, "?include=unresponsive")
				if asked.Code != each.asked {
					t.Fatalf("GET /v1/registry/%s?include=unresponsive: status %d, body %s; want %d", each.sessionID, asked.Code, asked.Body.String(), each.asked)
				}
				if each.asked == http.StatusOK && !strings.Contains(asked.Body.String(), `"state":"unresponsive"`) {
					t.Fatalf("GET /v1/registry/%s?include=unresponsive answers %s, want state unresponsive", each.sessionID, asked.Body.String())
				}
				if plain := rig.registryRoute(t, each.sessionID, ""); plain.Code != http.StatusNotFound {
					t.Fatalf("GET /v1/registry/%s: status %d, body %s; want 404", each.sessionID, plain.Code, plain.Body.String())
				}
			})
		}
	})

	t.Run("GET /v1/sessions", func(t *testing.T) {
		for _, each := range []struct {
			query string
			want  []string
		}{
			{"?include=unresponsive", []string{answered, answeredAgent}},
			{"", nil},
			{"?include=unresponsive&ids=" + strings.Join([]string{answered, silent, unheld}, ","), []string{answered}},
			{"?include=unresponsive&title=" + answeredAgent, []string{answeredAgent}},
			{"?include=unresponsive&dir=/nowhere", nil},
		} {
			t.Run(each.query, func(t *testing.T) {
				listed := rig.sessionsRoute(t, each.query)
				for _, sessionID := range all {
					row, found := listed[sessionID]
					if found != slices.Contains(each.want, sessionID) {
						t.Fatalf("GET /v1/sessions%s lists %s: %t, want %t; rows %+v", each.query, sessionID, found, !found, listed)
					}
					if !found {
						continue
					}
					record := records[sessionID]
					if row.State != session.Unresponsive || row.Title != record.Title || row.LastSeen != record.LastSeen ||
						!reflect.DeepEqual(row.Capabilities, []string{"aside", "btw"}) || !reflect.DeepEqual(row.Topics, record.Topics) {
						t.Fatalf("GET /v1/sessions%s lists %+v, want %s unresponsive with its record's title, capabilities, topics and last_seen %d",
							each.query, row, sessionID, record.LastSeen)
					}
				}
			})
		}
	})

	t.Run("POST /v1/messages/send", func(t *testing.T) {
		for _, sessionID := range []string{answered, answeredAgent} {
			t.Run(sessionID, func(t *testing.T) {
				sent := rig.send(t, sessionID, nil)
				sent.requireAnswer(t, "a send to "+sessionID+", whose plugin answers the probe", sessionStateConnected, session.Unresponsive)
				if sent.Recipient != sessionID || sent.LastSeen != records[sessionID].LastSeen {
					t.Fatalf("the send to %s answers %s, want recipient %s and its record's last_seen %d", sessionID, sent.raw, sessionID, records[sessionID].LastSeen)
				}
				if held := rig.storedOn(t, contracts.LegacyAgentSubject(sessionID)); held != 1 {
					t.Fatalf("the stream holds %d messages for %s, want the one the send stored", held, sessionID)
				}
				if count, data := handoffs(t, rig.harness.client, sessionID); count != 0 {
					t.Fatalf("the send to %s, whose plugin answers the probe, was handed to its daemon: %s", sessionID, data)
				}
			})
		}

		for _, sessionID := range []string{silent, unheld} {
			t.Run(sessionID, func(t *testing.T) {
				stopped := rig.send(t, sessionID, nil)
				stopped.requireAnswer(t, "a send to "+sessionID+", whose probe nothing answers", sessionStateStopped, session.Gone)
				if held := rig.storedOn(t, contracts.LegacyAgentSubject(sessionID)); held != 1 {
					t.Fatalf("the stream holds %d messages for %s, want the one the send stored", held, sessionID)
				}
				awaitWake(t, wakes, wakeKindAgent, sessionID)
			})
		}

		t.Run(silentAgent, func(t *testing.T) {
			handed := rig.send(t, silentAgent, nil)
			if handed.status != http.StatusOK || handed.Recipient != silentAgent || handed.State != "" || handed.RecipientState != string(session.Gone) {
				t.Fatalf("a send to the Legion agent %s, whose relay subscriber is silent: status %d, body %s; want 200 handed off to its daemon",
					silentAgent, handed.status, handed.raw)
			}
			if count, data := handoffs(t, rig.harness.client, silentAgent); count != 1 {
				t.Fatalf("the stream holds %d hand-offs for %s, want 1; the last: %s", count, silentAgent, data)
			}
			if held := rig.storedOn(t, contracts.LegacyAgentSubject(silentAgent)); held != 0 {
				t.Fatalf("the stream holds %d messages for %s, whose send was handed off, want none", held, silentAgent)
			}
		})

		requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, answered)
		requireNoWake(t, rig.deps.wakes, wakes, wakeKindAgent, answeredAgent)
	})

	for _, standIn := range silentStandIns {
		if standIn.probed.Load() == 0 {
			t.Fatal("a silent subscriber heard no probe, so no answer above met its silence")
		}
	}
}
