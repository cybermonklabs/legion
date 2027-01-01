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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	rigMachineID         = "test-machine"
	rigDispatchPrincipal = "system:serviceaccount:dispatch:example-dispatch"
	rigSharedToken       = "listener-shared-token"
	dispatchRigAgentWait = 200 * time.Millisecond
)

func useDispatchPrincipal(d *listenerDeps, principal string) {
	d.dispatchPrincipal = principal
}

func listenerForDispatch(t *testing.T, d *listenerDeps, routes http.Handler) (http.Handler, string) {
	t.Helper()
	useDispatchPrincipal(d, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	listener := apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: listenerRigLogger(t, "listener auth")}, routes)
	return listener, issuer.token(t, rigDispatchPrincipal)
}

func v1Routes(t *testing.T, d *listenerDeps) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	registerV1Routes(mux, d, rigMachineID, listenerRigLogger(t, "listener routes"))
	return mux
}

func stillRouteListeners(t *testing.T) (warm, cold *listenerDeps, sessionClock *clocktest.Fake) {
	t.Helper()
	sessionClock = clocktest.New(time.Now())
	acknowledgements := clocktest.New(time.Now())
	warm, cold = trailingListenersOn(t, sessionClock, []bus.ConnectOption{bus.WithPublishAcknowledgementClock(acknowledgements)})
	onStillClock(warm, sessionClock)
	onStillClock(cold, sessionClock)
	return warm, cold, sessionClock
}

func listenerRigLogger(t *testing.T, name string) *logging.Logger {
	t.Helper()
	logger, _ := listenerRigLog(t, name)
	return logger
}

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

func startListenerDelivery(t *testing.T, d *listenerDeps, configureRelay ...func(*sessionRelays)) *cmdtest.LockedBuffer {
	t.Helper()
	machineID := "dispatch-" + id.New()
	dedupeCache := dedupe.New[bus.MsgKey](10 * time.Minute)
	attemptCache := dedupe.New[bus.MsgKey](5 * time.Minute)
	t.Cleanup(dedupeCache.Stop)
	t.Cleanup(attemptCache.Stop)
	met := metrics.New()
	logger, logs := listenerRigLog(t, "delivery listener")
	config := listenerDeliveryHandlerConfig{
		client:                 d.client,
		forwardRole:            startRoleForward(d.client, clock.Real(), servesEachRole),
		registry:               d.registry,
		sessions:               d.sessions,
		machineID:              rigMachineID,
		dedupeCache:            dedupeCache,
		attemptCache:           attemptCache,
		logger:                 logger,
		messagesReceived:       met.NewCounter("rig_messages_received", "test"),
		messagesDelivered:      met.NewCounter("rig_messages_delivered", "test"),
		messagesNAKed:          met.NewCounter("rig_messages_naked", "test"),
		deliveryDuration:       met.NewHistogram("rig_delivery_duration", "test", metrics.DefaultBuckets),
		unplaceableRetryWindow: dispatchRigAgentWait,
		deferredUnplaceable:    newUnplaceableDeferrals(dispatchRigAgentWait),
		roleKeepDrains:         newRoleKeepGuards(),
		followedWakes:          &followedWakeMemo{},
		reports:                newTestReportKeeper(t, d.delivery.clk()),
		undecided:              newUndecidedMessages(&firstReadiness{}),
		clock:                  d.delivery.clock,
		now:                    time.Now,
		publishDeadLetter:      d.client.PublishOwnNotice,
		publishExpiryNotice:    d.client.PublishKeptCopyExpiry,
		keepPublish:            d.client.PublishStoredAckKeptFor,
		consumerGrant:          &consumerGrantAnswer{},
	}
	config = wireTestRoleForwarder(t, config)
	delivery, err := connectSessionDelivery([]string{testnats.URL(t)},
		inactiveThresholdFor(d.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval), d.client, config.logger, heldClient(t)...)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	delivery.clock = d.clock
	config.consumerGrant.set(delivery.holdsConsumerGrant)
	relays, err := startSessionRelays(delivery, config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	for _, configure := range configureRelay {
		configure(relays)
	}
	relays.setOwned(endlessTerm())
	d.consumers = delivery
	rig := startReceiverRigOnHeldLeaseClock(t, d.client.Conn.ConnectedUrl(), machineID, "pod-a", jetStreamDeliveryHandler(config), testReceiveTiming(), testLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	d.receiver = rig.receiver
	return logs
}

func recordsFor(records []deliveryRecord, sessionID string) []deliveryRecord {
	var found []deliveryRecord
	for _, record := range records {
		if record.SessionID == sessionID {
			found = append(found, record)
		}
	}
	return found
}

func roleOf(frames []relayedFrame) string {
	if len(frames) == 0 {
		return ""
	}
	return frames[0].item.Role
}

type listenerRig struct {
	warm         *listenerDeps
	cold         *listenerDeps
	listener     http.Handler
	token        string
	deliveryLog  *cmdtest.LockedBuffer
	sessionClock *clocktest.Fake
	nats         string
}

func newListenerRig(t *testing.T, coldClock clock.Clock, configureRelay ...func(*sessionRelays)) *listenerRig {
	t.Helper()
	warm, cold, sessionClock := stillRouteListeners(t)
	deliveryLog := startListenerDelivery(t, warm, configureRelay...)
	if coldClock != nil {
		cold.clock = coldClock
	}
	mux := http.NewServeMux()
	registerV1Routes(mux, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	listener, token := listenerForDispatch(t, cold, mux)
	return &listenerRig{warm: warm, cold: cold, listener: listener, token: token,
		deliveryLog: deliveryLog, sessionClock: sessionClock, nats: testnats.URL(t)}
}

func (rig *listenerRig) dispatchRequest(t *testing.T, name, target, role string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.listener.ServeHTTP(recorder, dispatchsRequest(t, name, target, role, "", "Bearer "+rig.token))
	return recorder
}

func dispatchsRequest(t *testing.T, name, target, role, text, authorize string) *http.Request {
	t.Helper()
	made, ok := loadDispatchFrames(t).Requests[name]
	if !ok {
		t.Fatalf("%s holds no request %q", dispatchFramesFile, name)
	}
	path := strings.Replace(made.Target, "/"+dispatchRequestTarget, "/"+target, 1)
	if role != "" {
		path = strings.Replace(path, "/"+dispatchRequestRole, "/"+role, 1)
	}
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
	if made.Reads != "" {
		request.Header.Set(listenerwire.ReadsHeader, made.Reads)
	}
	if authorize != "" {
		request.Header.Set("Authorization", authorize)
	}
	return request
}

type rigSession struct {
	id      string
	title   string
	standIn *sessionStandIn
}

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

func (rig *listenerRig) registerSession(t *testing.T, sessionID, title string) *rigSession {
	t.Helper()
	registered := rig.register(t, sessionID, title)
	if _, err := rig.cold.sessions.Get(sessionID); err == nil {
		t.Fatalf("the listener Dispatch asks already holds %s, so its read-through is not under test", sessionID)
	}
	return registered
}

func (rig *listenerRig) endSession(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.warm.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("end %s: %v", sessionID, err)
	}
}

func (s *rigSession) awaitFrame(t *testing.T) string {
	t.Helper()
	frame := testwait.Receive(t, "a frame to reach "+s.id+"'s own consumer", s.standIn.frames)
	return string(frame.msg.Data)
}

func (rig *listenerRig) claim(t *testing.T, sessionID, role string) {
	t.Helper()
	if recorder := postRoleClaim(roleSetHandler(rig.warm, rigMachineID, rig.warm.delivery.logger), sessionID, role, "", false); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s", sessionID, role, recorder.Code, recorder.Body.String())
	}
}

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

func (rig *listenerRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	stored, err := readStored(testwait.Context(t), rig.warm.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return stored
}

func (rig *listenerRig) nothingStoredFor(t *testing.T, s *rigSession) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	if stored := rig.stored(t, subject); len(stored) != 0 {
		t.Fatalf("the stream holds %d copies on %s, the first %s, want nothing: %s would be relayed it",
			len(stored), subject, stored[0].Data, s.id)
	}
}

func (rig *listenerRig) nothingRelayedTo(t *testing.T, s *rigSession) {
	t.Helper()
	if frames := rig.relayedBeforeMarker(t, s, "relay-marker-"); len(frames) != 0 {
		frame := frames[0]
		t.Fatalf("%s's stand-in received %s (event %s, topic %s) before the marker stored after the answer, want nothing: %s was relayed a copy",
			s.id, frame.msg.Data, frame.item.EventID, frame.item.Topic, s.id)
	}
}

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

func (rig *listenerRig) storeMarker(t *testing.T, s *rigSession, prefix string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	marker := listenerTestEnvelope(subject, prefix+id.New())
	if _, err := rig.warm.client.JS().Publish(subject, marshalListenerEnvelope(t, marker), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker
}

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

func requireNotKept(t *testing.T, answer *httptest.ResponseRecorder, role string) {
	t.Helper()
	var refusal struct {
		listenerwire.RoleRefusal
		Code string `json:"code"`
	}
	if json.Unmarshal(answer.Body.Bytes(), &refusal) != nil ||
		answer.Code != http.StatusNotFound || refusal.Code != "role_not_kept" || refusal.Reason != "unclaimed" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Fatalf("the listener answered %d %s, want a 404 for role %s with code role_not_kept, reason unclaimed, saying nothing was kept because the send names no source_session",
			answer.Code, answer.Body.String(), role)
	}
}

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

func refusedForRole(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefusalNaming(t, what, response.Code, response.Body.String(), http.StatusForbidden, "role")
}

func accountTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-account-token")
	rotateAccountToken(t, path, token)
	return path
}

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
