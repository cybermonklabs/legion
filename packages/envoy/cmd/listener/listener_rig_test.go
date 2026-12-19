package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// This file is the listener's side of the checks that span the listener and Dispatch: the
// listener tests that stand in for Dispatch's sends (dispatch_*_test.go), the listeners they
// serve, and Dispatch's principal at the listener. Dispatch's side of each such check is a test of
// internal/dispatch (its outbox's and its envoy client's tests), which drives the listener's own
// binary (listenerservertest) and writes the requests and the frames these tests make
// (dispatchFramesFile).

const (
	// rigMachineID is the machine both listeners and every session of these tests run on, as the
	// rest of the package's tests spell it: a session entry must carry this id for this machine's
	// listener to relay it.
	rigMachineID = "test-machine"
	// rigDispatchPrincipal is Dispatch's own service account, the principal the listener takes a
	// role mark from (ENVOY_DISPATCH_PRINCIPAL).
	rigDispatchPrincipal = "system:serviceaccount:dispatch:example-dispatch"
	// rigSharedToken is the listener's shared bearer, ENVOY_API_TOKEN.
	rigSharedToken = "listener-shared-token"
	// dispatchRigAgentWait is the delivery listener's agent wait (ENVOY_UNPLACEABLE_RETRY_WINDOW,
	// a minute in production): a copy for a session with no record waits this long before its wake
	// is reported. The wait is the NATS server's redelivery delay (NakWithDelay), which no clock of
	// this module reaches, so the rig passes a short one; a row reads it only as a lower bound of
	// when the wake is stored, which a slow machine can only make later.
	dispatchRigAgentWait = 200 * time.Millisecond
)

// useDispatchPrincipal names principal as Dispatch's on d, as main.go sets it from
// ENVOY_DISPATCH_PRINCIPAL: the one verified principal whose sends may carry a role mark or the
// source dispatch.
func useDispatchPrincipal(d *listenerDeps, principal string) {
	d.dispatchPrincipal = principal
}

// dispatchsListener is the listener Dispatch sends through: it names Dispatch's principal on d
// (useDispatchPrincipal) and answers routes, d's, behind the API auth of a projected-token issuer
// that proves it. It returns that listener and the file of a token the issuer minted for the
// principal, Dispatch's identity as cmd/dispatch reads it from ENVOY_ACCOUNT_TOKEN_FILE. Every
// Dispatch send carries source dispatch, which a listener takes from that principal alone.
func dispatchsListener(t *testing.T, d *listenerDeps, routes http.Handler) (http.Handler, string) {
	t.Helper()
	useDispatchPrincipal(d, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	listener := apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "listener auth")}, routes)
	return listener, accountTokenFile(t, issuer.token(t, rigDispatchPrincipal))
}

// accountTokenFile writes token into a file of its own, as the kubelet projects Dispatch's
// service-account token, and returns its path.
func accountTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-account-token")
	rotateAccountToken(t, path, token)
	return path
}

// rotateAccountToken replaces the token in path at once, as the kubelet rewrites a projected
// token before it expires.
func rotateAccountToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the account token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("replace the account token: %v", err)
	}
}

// v1Routes is d's /v1 mux, with no API auth in front of it.
func v1Routes(t *testing.T, d *listenerDeps) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	registerV1Routes(mux, d, rigMachineID, listenerRigLogger(t, "listener routes"))
	return mux
}

// stillRouteListeners is trailingListenersOn on a fake session clock of its own, with both
// listeners' routes on that clock too (onStillClock), and so the warm one's registration consumer
// calls once its delivery starts (startListenerDelivery): a fake that stands where it was made
// until a row moves it, so no budget or read bound a route times on that clock ends a request
// because the machine is slow, the send route's budget (listenerSendRequestBudget) and the publish
// route's role delivery window (publishDeliveryWindow) among them. A bound a route times on the
// wall clock (GET /v1/sessions' read bound) runs as it does in production. A row that asserts one
// of the bounds on the fake gives the listener a fake of its own and moves it; trailingListeners
// leaves the routes on the real clock.
//
// The bus client both listeners share (trailingListenersOn) waits for the stream's
// acknowledgement of each stored publish on a clocktest.Fake of its own that nothing moves
// (bus.WithPublishAcknowledgementClock), in place of the wall clock's publishBound, so a stored
// publish on it - either listener's, and the delivery's startListenerDelivery runs over the warm
// one - ends when the stream answers or its caller's own bound ends, and never because the machine
// is slow. The agent delivery's wake report is what needs it (storeAgentWake): its one attempt is
// bounded on the delivery configuration's still fake (trailingListenersOn), so with this wait it
// ends by no clock, and an acknowledgement the stream sends late is waited for rather than sending
// the copy back to be reported again (TestDispatchQueuesATargetedMessageForASessionNoStoreHolds).
func stillRouteListeners(t *testing.T) (warm, cold *listenerDeps, sessionClock *clocktest.Fake) {
	t.Helper()
	sessionClock = clocktest.New(time.Now())
	acknowledgements := clocktest.New(time.Now())
	warm, cold = trailingListenersOn(t, sessionClock, []bus.ConnectOption{bus.WithPublishAcknowledgementClock(acknowledgements)})
	onStillClock(warm, sessionClock)
	onStillClock(cold, sessionClock)
	return warm, cold, sessionClock
}

// listenerRigLogger writes the listener's own log lines into the test's output, but only when the
// test fails: a passing test would otherwise print a delivery log nobody reads.
func listenerRigLogger(t *testing.T, name string) *logging.Logger {
	t.Helper()
	logger, _ := listenerRigLog(t, name)
	return logger
}

// listenerRigLog is listenerRigLogger answering also the lines written, for a test that reads them.
func listenerRigLog(t *testing.T, name string) (*logging.Logger, *cmdtest.LockedBuffer) {
	t.Helper()
	lines := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s log:\n%s", name, lines.String())
		}
	})
	return logging.NewWithWriter("test", lines), lines
}

// startListenerDelivery runs the listener's own delivery loop over d: the durable JetStream
// subscription main binds, and the relay of the session consumers main starts beside it. A frame
// stored through /v1/messages/send is then relayed to the session's own consumer exactly as the
// listener relays it, so a delivery is observed where the agent would receive it rather than in a
// log line. It answers the delivery log, for a test that reads its lines, and names the durable in
// d.consumer, as main does, for a test that reads what it acknowledged.
func startListenerDelivery(t *testing.T, d *listenerDeps, configureRelay ...func(*sessionRelays)) *cmdtest.LockedBuffer {
	t.Helper()
	dedupeCache := dedupe.New(10 * time.Minute)
	attemptCache := dedupe.New(5 * time.Minute)
	t.Cleanup(dedupeCache.Stop)
	t.Cleanup(attemptCache.Stop)
	met := metrics.New()
	logger, logs := listenerRigLog(t, "delivery listener")
	config := listenerDeliveryHandlerConfig{
		client:      d.client,
		forwardRole: startRoleForward(d.client, clock.Real()),
		registry:    d.registry,
		sessions:    d.sessions,
		machineID:   rigMachineID,
		// The delivery config resolves the entry from its own sessions field and hands it to
		// session.Resolve, which holds no registry of its own.
		dedupeCache:       dedupeCache,
		attemptCache:      attemptCache,
		logger:            logger,
		messagesReceived:  met.NewCounter("rig_messages_received", "test"),
		messagesDelivered: met.NewCounter("rig_messages_delivered", "test"),
		messagesNAKed:     met.NewCounter("rig_messages_naked", "test"),
		deliveryDuration:  met.NewHistogram("rig_delivery_duration", "test", metrics.DefaultBuckets),
		// A copy for a session with no record - the copy Dispatch queues for a session no store
		// holds - waits once for the rig's agent wait, as main.go's waits for its minute, and then
		// its agent wake is reported here. Every other copy in these tests is for a session with
		// a record, which no wait touches.
		unplaceableRetryWindow: dispatchRigAgentWait,
		// The set every handler built from one config shares; main.go builds one for the whole
		// process and passes it through deliveryConfig, so a durable rebound after a flap draws on
		// the budget its predecessor held rather than opening a second one.
		deferredUnplaceable: newUnplaceableDeferrals(dispatchRigAgentWait),
		// The guards two drains of one role take inside one listener, which main.go keeps one set
		// of for the process. This rig needs one because the handler refuses a config without
		// it; nothing here keeps a role message.
		roleKeepDrains: newRoleKeepGuards(),
		followedWakes:  &followedWakeMemo{},
		// The handler's bounds and pauses run on the clock d's routes give their handovers.
		clock: d.delivery.clock,
		// The listener's clock, and its dead letter's and expiry notice's publishes, as main.go sets them.
		now:                 time.Now,
		publishDeadLetter:   d.client.PublishStoredAs,
		publishExpiryNotice: d.client.PublishKeptCopyExpiry,
		keepPublish:         d.client.PublishStoredAckKeptFor,
		// Whether the rig's NATS user holds the session consumers' calls: the answer of the
		// session delivery opened below, set there as main.go sets it.
		consumerGrant: &consumerGrantAnswer{},
	}
	// The role lane's forwards run off the handler, as main.go wires them (wireRoleForwarder).
	config = wireTestRoleForwarder(t, config)
	// The connection carries the threshold the listener's own windows derive, as main opens it
	// (inactiveThresholdFor): nothing here waits one out, but no rig creates a consumer under a
	// threshold the deployment would not.
	delivery, err := connectSessionDelivery([]string{testnats.URL(t)},
		inactiveThresholdFor(d.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval), d.client, config.logger)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	// A registration's consumer calls are bounded on the clock d's routes run on
	// (sessionDelivery.clock), as a test that holds the registration route's bounds on a fake
	// hands them the same fake: the real clock for d on the real clock. Set before the relays
	// start.
	delivery.clock = d.clock
	config.consumerGrant.set(delivery.holdsConsumerGrant)
	relays, err := startSessionRelays(delivery, config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	// The relays stop within the shared wait's bound: a relay still running there is warned of
	// in the delivery log, which a failed test prints.
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	// Configure before ownership can start relay runs: they read these fields without locks.
	for _, configure := range configureRelay {
		configure(relays)
	}
	// This listener holds the machine's durable binding, which is what makes it relay the
	// sessions it registered (sessionRelays.setOwned).
	relays.setOwned(true)
	d.consumers = delivery
	durable := "listener-dispatch-" + id.New()
	subscription, err := startListenerSubscription(t.Context(), d.client, durable, jetStreamDeliveryHandler(config))
	if err != nil {
		t.Fatalf("bind the listener's durable consumer: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	d.consumer = durable
	return logs
}

// recordsFor is the records among records that name sessionID.
func recordsFor(records []deliveryRecord, sessionID string) []deliveryRecord {
	var found []deliveryRecord
	for _, record := range records {
		if record.SessionID == sessionID {
			found = append(found, record)
		}
	}
	return found
}

// roleOf is the role mark of the first of frames, "" when there is none.
func roleOf(frames []relayedFrame) string {
	if len(frames) == 0 {
		return ""
	}
	return frames[0].item.Role
}

// listenerRig is the pair of listeners a test that stands in for Dispatch drives.
type listenerRig struct {
	// warm is the listener the sessions register through. Put is write-through, so its cache
	// holds every session this rig registers, and its delivery loop is the one that pushes
	// their frames - the listener process the agents are talking to.
	warm *listenerDeps
	// cold is the listener Dispatch asks. Its session cache stopped following the bucket before
	// any of these sessions registered (trailingListeners), which is the state a listener is in
	// while its cache refills after the session bucket was recreated, and the state it is in for
	// the moment after another listener registered a session. Asking it is therefore asking with
	// a cold cache while the record is in the bucket.
	cold *listenerDeps
	// listener is the cold listener's /v1 behind the API auth of a listener that names Dispatch's
	// principal (dispatchsListener), as Dispatch reaches it, and token is Dispatch's identity
	// there.
	listener http.Handler
	token    string
	// deliveryLog is the warm listener's delivery log, which a test reads for the lines its
	// delivery of a copy writes.
	deliveryLog *cmdtest.LockedBuffer
	// sessionClock is the clock both listeners' session registries stamp each registration with
	// and judge each session's state by, and both listeners' routes bound their own work on
	// (stillRouteListeners) unless a test gave the cold listener a clock of its own: a fake that
	// stands at the moment the rig was built until a row moves it.
	sessionClock *clocktest.Fake
	// nats is the rig's own NATS account, where a session a row registers stands in.
	nats string
}

// newListenerRig builds both listeners over one NATS, the warm one with its delivery running, the
// cold one behind the API auth of a listener that names Dispatch's principal, and coldClock, when
// it is set, as the clock of the bounds the cold listener holds in its own process
// (listenerDeps.clock), set before it serves a request.
func newListenerRig(t *testing.T, coldClock clock.Clock, configureRelay ...func(*sessionRelays)) *listenerRig {
	t.Helper()
	warm, cold, sessionClock := stillRouteListeners(t)
	deliveryLog := startListenerDelivery(t, warm, configureRelay...)
	if coldClock != nil {
		cold.clock = coldClock
	}
	mux := http.NewServeMux()
	registerV1Routes(mux, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	listener, tokenFile := dispatchsListener(t, cold, mux)
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatalf("read Dispatch's account token: %v", err)
	}
	return &listenerRig{warm: warm, cold: cold, listener: listener, token: strings.TrimSpace(string(token)),
		deliveryLog: deliveryLog, sessionClock: sessionClock, nats: testnats.URL(t)}
}

// dispatchRequest is the request of dispatchFramesFile named name, as Dispatch's envoy client
// makes it of the listener, made of the cold listener for target and, a send for a role, role, on
// Dispatch's own identity, and the listener's answer.
func (rig *listenerRig) dispatchRequest(t *testing.T, name, target, role string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.listener.ServeHTTP(recorder, dispatchsRequest(t, name, target, role, "", "Bearer "+rig.token))
	return recorder
}

// dispatchsRequest is the request of dispatchFramesFile named name, as Dispatch's envoy client
// makes it of the listener, for target and, a send for a role, role, presenting authorize, and,
// where text is set, a send of text under a key of its own.
func dispatchsRequest(t *testing.T, name, target, role, text, authorize string) *http.Request {
	t.Helper()
	made, ok := loadDispatchFrames(t).Requests[name]
	if !ok {
		t.Fatalf("%s holds no request %q", dispatchFramesFile, name)
	}
	path := strings.Replace(made.Target, "/"+dispatchRequestTarget, "/"+target, 1)
	var body io.Reader
	if made.Body != "" {
		var fields map[string]any
		if err := json.Unmarshal([]byte(made.Body), &fields); err != nil {
			t.Fatalf("decode %s's body of %q: %v", dispatchFramesFile, name, err)
		}
		if fields["target_session"] != dispatchRequestTarget {
			t.Fatalf("%s's %q is for %v, want %s", dispatchFramesFile, name, fields["target_session"], dispatchRequestTarget)
		}
		fields["target_session"] = target
		if role != "" {
			if fields["role"] != dispatchRequestRole {
				t.Fatalf("%s's %q is for role %v, want %s", dispatchFramesFile, name, fields["role"], dispatchRequestRole)
			}
			fields["role"] = role
		}
		if text != "" {
			fields["message"], fields["idempotency_key"] = text, "key of "+text
		}
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("encode %q for %s: %v", name, target, err)
		}
		body = bytes.NewReader(encoded)
	}
	request := httptest.NewRequestWithContext(testwait.Context(t), made.Method, path, body)
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	return request
}

// rigSession is a registered session on consumer delivery, with a stand-in of its own on the
// session's relay subject: the NATS consumer a plugin holds, which records every frame the
// listener relays to it (startSessionStandIn, session_relay_test.go).
type rigSession struct {
	id      string
	title   string
	standIn *sessionStandIn
}

// register registers sessionID through the warm listener on consumer delivery, with a stand-in of
// its own taking its frames. A registration of a session that ran before, the same id coming back,
// is one too.
func (rig *listenerRig) register(t *testing.T, sessionID, title string) *rigSession {
	t.Helper()
	standIn := startSessionStandIn(t, rig.nats, sessionID, answerDone)
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          []string{},
		"title":           title,
		"dir":             "/test/" + sessionID,
		"capabilities":    []string{"aside", "btw", "steer"},
		"delivery":        map[string]any{"consumer": true, "epoch": "rig-" + id.New()},
	})
	if err != nil {
		t.Fatalf("marshal %s's registration: %v", sessionID, err)
	}
	recorder := httptest.NewRecorder()
	subscribeHandler(rig.warm, rigMachineID, listenerRigLogger(t, "warm listener")).
		ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"mode":"consumer"`) {
		t.Fatalf("register %s on consumer delivery: status %d %s", sessionID, recorder.Code, recorder.Body.String())
	}
	return &rigSession{id: sessionID, title: title, standIn: standIn}
}

// registerSession is register of a session the listener Dispatch asks has not seen: a rig whose
// cold cache already held the session would prove nothing of that listener's read-through.
func (rig *listenerRig) registerSession(t *testing.T, sessionID, title string) *rigSession {
	t.Helper()
	registered := rig.register(t, sessionID, title)
	if _, err := rig.cold.sessions.Get(sessionID); err == nil {
		t.Fatalf("the listener Dispatch asks already holds %s, so its read-through is not under test", sessionID)
	}
	return registered
}

// endSession removes a session from the bucket, as its plugin does when the agent stops. Nothing
// is left for any listener to read.
func (rig *listenerRig) endSession(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.warm.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("end %s: %v", sessionID, err)
	}
}

// awaitFrame waits for the next frame the listener relayed to this session, as the envelope its
// consumer carried.
func (s *rigSession) awaitFrame(t *testing.T) string {
	t.Helper()
	frame := testwait.Receive(t, "a frame to reach "+s.id+"'s own consumer", s.standIn.frames)
	return string(frame.msg.Data)
}

// claimRoleAs has sessionID claim role outright through the warm listener's claim route, as a
// session's plugin does, and answers what went wrong, "" when the claim landed. It returns rather
// than failing the test, since a row also runs it from the listener's own goroutine.
func (rig *listenerRig) claimRoleAs(sessionID, role string) string {
	if recorder := postRoleClaim(roleSetHandler(rig.warm, rigMachineID, rig.warm.delivery.logger), sessionID, role, "", false); recorder.Code != http.StatusOK {
		return fmt.Sprintf("%s claims %s: status %d %s", sessionID, role, recorder.Code, recorder.Body.String())
	}
	return ""
}

func (rig *listenerRig) claim(t *testing.T, sessionID, role string) {
	t.Helper()
	if failure := rig.claimRoleAs(sessionID, role); failure != "" {
		t.Fatal(failure)
	}
}

// crash stops a session as a process that died does: its relay subscription goes with its
// connection, and its registration ages past the live window of the rig's session clock, which
// both listeners judge it by, with nothing else of it changed, so the listener still holds its
// consumer and the role's claim still names it.
func (rig *listenerRig) crash(t *testing.T, s *rigSession) {
	t.Helper()
	s.standIn.close()
	sessions, err := rig.warm.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	stored, err := sessions.Get(s.id)
	if err != nil {
		t.Fatalf("read %s's registration: %v", s.id, err)
	}
	var entry session.SessionEntry
	if err := json.Unmarshal(stored.Value(), &entry); err != nil {
		t.Fatalf("decode %s's registration: %v", s.id, err)
	}
	entry.UpdatedAt = rig.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode %s's registration: %v", s.id, err)
	}
	if _, err := sessions.Put(s.id, value); err != nil {
		t.Fatalf("age %s's registration: %v", s.id, err)
	}
}

// stored is every message the stream holds on subject, in stream order, read through the warm
// listener's client.
func (rig *listenerRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	stored, err := readStored(testwait.Context(t), rig.warm.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return stored
}

// storedWith is how many of the messages the stream holds on subject carry text.
func (rig *listenerRig) storedWith(t *testing.T, subject, text string) int {
	t.Helper()
	carrying := 0
	for _, message := range rig.stored(t, subject) {
		if bytes.Contains(message.Data, []byte(text)) {
			carrying++
		}
	}
	return carrying
}

// nothingStoredFor fails the test when the stream holds a copy on s's agent subject. The listener
// relays a session only what the stream holds on that subject (sessionRelays), and Dispatch's send
// stores there through the listener's send route, so a stream that holds nothing there for a send
// that committed nothing is a session that was sent nothing and will be sent nothing.
func (rig *listenerRig) nothingStoredFor(t *testing.T, s *rigSession) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	if stored := rig.stored(t, subject); len(stored) != 0 {
		t.Fatalf("the stream holds %d copies on %s, the first %s, want nothing: %s would be relayed it",
			len(stored), subject, stored[0].Data, s.id)
	}
}

// nothingRelayedTo fails the test when a frame has reached s's stand-in, proving the absence with
// a marker rather than a window: no frame may reach the stand-in before a marker stored on s's
// agent subject (relayedBeforeMarker). s's consumer follows its agent subject in each form, the
// project forms (contracts.AgentSubject) beside the legacy one (bus.SessionConsumerFilters), so
// every copy the stream held for s on any of them when the marker was stored reaches the
// stand-in before the marker. The stream holds the marker on s's legacy agent subject from then
// on, so nothingStoredFor reads that subject before this.
func (rig *listenerRig) nothingRelayedTo(t *testing.T, s *rigSession) {
	t.Helper()
	if frames := rig.relayedBeforeMarker(t, s, "relay-marker-"); len(frames) != 0 {
		frame := frames[0]
		t.Fatalf("%s's stand-in received %s (event %s, topic %s) before the marker stored after the answer, want nothing: %s was relayed a copy",
			s.id, frame.msg.Data, frame.item.EventID, frame.item.Topic, s.id)
	}
}

// relayedBeforeMarker stores a marker envelope on s's legacy agent subject, its dedupe key prefix
// prefix (storeMarker), and answers every frame that reached s's stand-in before the marker, in
// the order they reached it, each waited for through the shared wait. The listener relays a
// session's consumer in stream order (sessionRelays), so every copy the stream held on a subject
// s's consumer follows when the marker was stored is among them: what reached s is read by a
// later action rather than a window.
func (rig *listenerRig) relayedBeforeMarker(t *testing.T, s *rigSession, prefix string) []relayedFrame {
	t.Helper()
	marker := rig.storeMarker(t, s, prefix)
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the marker stored on %s to reach %s's stand-in", marker.Topic, s.id), s.standIn.frames)
		if frame.item.EventID == marker.EventID {
			return frames
		}
		frames = append(frames, frame)
	}
}

// storeMarker stores a marker envelope on s's legacy agent subject through the warm listener's
// client, its dedupe key prefix and a new id, and answers it, for a caller that reads s's frames up
// to the marker (relayedBeforeMarker).
func (rig *listenerRig) storeMarker(t *testing.T, s *rigSession, prefix string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	marker := listenerTestEnvelope(subject, prefix+id.New())
	if _, err := rig.warm.client.JS().Publish(subject, marshalListenerEnvelope(t, marker), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker
}

// heard waits through the shared wait until a copy of each of texts has reached s, then reads
// what else reached s by a later action rather than a window: the frames that reach s before a
// marker stored on s's agent subject (relayedBeforeMarker). s's consumer follows its agent subject
// alone (registerSession has it follow no topic), so every copy the stream held for s when the
// marker was stored reaches s before the marker. It answers the frames read that carry each of
// texts and of watched, by the text each carries; a frame that carries none of them is passed over.
func (rig *listenerRig) heard(t *testing.T, s *rigSession, texts []string, watched ...string) map[string][]relayedFrame {
	t.Helper()
	all := slices.Concat(texts, watched)
	frames := map[string][]relayedFrame{}
	take := func(frame relayedFrame) {
		for _, text := range all {
			if strings.Contains(string(frame.msg.Data), text) {
				frames[text] = append(frames[text], frame)
			}
		}
	}
	for {
		var missing []string
		for _, text := range texts {
			if len(frames[text]) == 0 {
				missing = append(missing, text)
			}
		}
		if len(missing) == 0 {
			break
		}
		take(testwait.Receive(t, fmt.Sprintf("a copy of each of %q at %s", missing, s.id), s.standIn.frames))
	}
	for _, frame := range rig.relayedBeforeMarker(t, s, "role-route-marker-") {
		take(frame)
	}
	return frames
}

// receivedOnce reports, with Errorf so a row's later checks still run, each of texts that did not
// reach s exactly once, and each copy that does not carry role as its mark when role is set.
func receivedOnce(t *testing.T, s *rigSession, role string, frames map[string][]relayedFrame, texts ...string) {
	t.Helper()
	for _, text := range texts {
		got := frames[text]
		if len(got) != 1 {
			t.Errorf("%s received %d copies of %q, want it once", s.id, len(got), text)
			continue
		}
		if role != "" && got[0].item.Role != role {
			t.Errorf("%s received %q marked with role %q, want %q", s.id, text, got[0].item.Role, role)
		}
	}
}

// sendWatch stands in front of a listener's /v1 and records the answer of every POST
// /v1/messages/send, and runs, once, the step a row sets to happen before the next send arrives.
type sendWatch struct {
	mu      sync.Mutex
	before  func()
	answers []watchedSend
}

type watchedSend struct {
	status int
	body   string
}

func (s *sendWatch) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send" {
			next.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		before := s.before
		s.before = nil
		s.mu.Unlock()
		if before != nil {
			before()
		}
		recorder := httptest.NewRecorder()
		next.ServeHTTP(recorder, r)
		s.mu.Lock()
		s.answers = append(s.answers, watchedSend{status: recorder.Code, body: recorder.Body.String()})
		s.mu.Unlock()
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	})
}

// requireNotKept fails the test unless answers is the listener's one answer to a send marked with
// role that kept nothing: 404, code role_not_kept (listenerwire.CodeRoleNotKept, spelled here so
// the row also runs against a listener that predates the code, and fails there on it), reason
// unclaimed, its error saying why.
func requireNotKept(t *testing.T, answers []watchedSend, role string) {
	t.Helper()
	var refusal struct {
		listenerwire.RoleRefusal
		Code string `json:"code"`
	}
	if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &refusal) != nil ||
		answers[0].status != http.StatusNotFound || refusal.Code != "role_not_kept" || refusal.Reason != "unclaimed" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Fatalf("the listener answered %+v, want one 404 for role %s with code role_not_kept, reason unclaimed, saying nothing was kept because the send names no source_session",
			answers, role)
	}
}

// listenerSend is one POST /v1/messages/send made straight to the listener Dispatch calls, as a
// Dispatch send with role set, presenting authorize; connectedOnly asks for a running session.
func listenerSend(handler http.Handler, target, role, key, authorize string, connectedOnly bool) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"from %s","payload":"{}","idempotency_key":%q,"role":%q,"connected_only":%t}`, target, key, key, role, connectedOnly)
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// refusedForRole fails the test unless response is the 403 naming the field role.
func refusedForRole(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefusalNaming(t, what, response.Code, response.Body.String(), http.StatusForbidden, "role")
}
