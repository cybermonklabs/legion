package main

// private_rig_test.go is the rig of the listener tests of dispatch://INFRA-6179 (private.<project>.
// and the listener's delivery gate): the listener's own /v1 routes, its Slack route, its session
// relays and its view of envoy_private_projects, in this process, over a real nats-server with
// JetStream whose listener user holds the grant a test chooses, with a broker stand-in for tokens
// (ciphertokentest.StubBroker, as edge_rig_test.go uses it). No Dispatch runs, and no environment
// variable turns any of this on. all_public_test.go uses it, and so do the tests of the private
// form, the delivery gate, limited members and Slack.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/natsgrant"
)

// privateRigMachine is the rig's listener's machine id, the one the relay rig's routes run as
// and its user's grant is rendered for.
const privateRigMachine = "test-machine"

// privateRigSlackTeam is the Slack team every Slack event the rig signs names.
const privateRigSlackTeam = "T0RIG"

// privateRigGrant is the grant the hub holds the listener's NATS user to.
type privateRigGrant int

const (
	// listenerStaticGrant is the listener's static grant of this build (natsgrant.Listener), which
	// names no envoy_private_projects: the hub refuses the bucket, as a hub with no auth service
	// does.
	listenerStaticGrant privateRigGrant = iota
	// listenerBucketGrant is the static grant and the reads of the bucket (natsgrant.KVRead), as
	// the auth service grants a listener: no write of a key and no create of the bucket.
	listenerBucketGrant
)

// privateRigOptions is what a test chooses of its rig.
type privateRigOptions struct {
	// grant is the listener user's grant.
	grant privateRigGrant
	// bucket has the hub's own user create the bucket, empty, before the listener starts, as
	// Dispatch does before its first key; otherwise no bucket exists until createBucket.
	bucket bool
	// roleLane opens the listener's role lane (bus.ConnectRoleLane) as its user, as main does.
	roleLane bool
}

// privateRig is the listener of a test of dispatch://INFRA-6179: the relay rig's /v1 routes and
// session relays (relayRig) on a hub of its own, its view of the bucket (view) under a clock the
// test moves (clock.advance moves it, edge_rig_test.go's edgeClock), its Slack route, the two
// starting gates main puts in front of /v1 and the webhooks (handler), the broker stand-in
// (broker, caller), and the hub's own user (admin), which writes the bucket as Dispatch does and
// reads what the stream stored.
type privateRig struct {
	*relayRig
	server      *testnats.Server
	adminURL    string
	admin       *natsgo.Conn
	adminJS     natsgo.JetStreamContext
	view        *privateProjects
	clock       *edgeClock
	broker      *ciphertokentest.StubBroker
	caller      *ciphertokentest.Caller
	handler     http.Handler
	v1Gate      *startingGate
	webhookGate *startingGate
	lane        *bus.Client
	viewStarted bool
}

// newPrivateRig starts a hub whose listener user holds options.grant and whose own user, admin,
// holds every subject, and the listener over it, its view built and not yet started (startView):
// until it starts, /v1 and the Slack route answer their gate's "service starting".
func newPrivateRig(t *testing.T, options privateRigOptions) *privateRig {
	t.Helper()
	grant := natsgrant.Listener(privateRigMachine)
	if options.grant == listenerBucketGrant {
		grant.Publish = append(grant.Publish, natsgrant.KVRead(privatebucket.Bucket)...)
	}
	server, uri := testnats.StartConfig(t, privateRigConfig(grant), []string{"-js"}, false)
	rig := &privateRig{server: server, adminURL: privateRigUser(t, uri, "admin"), clock: &edgeClock{}}
	rig.admin = testnats.Connect(t, rig.adminURL)
	t.Cleanup(rig.admin.Close)
	js, err := rig.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's own user: %v", err)
	}
	rig.adminJS = js
	if options.bucket {
		rig.createBucket(t)
	}

	listenerURL := privateRigUser(t, uri, "listener")
	rig.relayRig = newRelayRigUnownedOn(t, listenerURL, relayPauseFirst, relayPauseMax, nil)
	rig.relays.receiptWait = relayReceiptWait
	rig.relays.setOwned(true)
	withPublishRoute(t, rig.deps)
	logger := rig.harness.config.logger
	wakes, stopWakes := context.WithCancel(context.Background())
	t.Cleanup(stopWakes)
	rig.deps.wakes = newWakeReporter(wakes, rig.harness.client)

	rig.view = newPrivateProjects(logger)
	rig.view.now = rig.clock.now
	rig.deps.privateProjects = rig.view
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rig.view.end(ctx)
	})

	if options.roleLane {
		lane, _, err := bus.ConnectRoleLane([]string{listenerURL}, privateRigMachine, rig.harness.coreHandler, bus.WithLogger(logger.Slog()))
		if err != nil {
			t.Fatalf("open the role lane as the listener's user: %v", err)
		}
		t.Cleanup(lane.Close)
		rig.lane = lane
	}

	// The listener's /v1 and Slack routes as main mounts them: each behind its starting gate,
	// both gates waiting for the view's first answer, /v1 behind apiAuth with broker tokens.
	rig.broker = ciphertokentest.NewStubBroker(t)
	rig.caller = ciphertokentest.NewCaller(t)
	rig.v1Gate = newStartingGate("v1", logger, rig.view.answeredCh())
	rig.v1Gate.open(rig.mux)
	rig.webhookGate = newStartingGate("webhook", logger, rig.view.answeredCh())
	hooks := webhookRoutes(&webhook.WebhookConfig{Slack: &webhook.SlackWebhook{Secret: webhookSecret}, BodyBudget: webhook.DefaultBodyBudget},
		metrics.New().NewCounter(webhookBodyRefusedMetric, "test"), rig.view)
	openWebhooks(rig.webhookGate, hooks, rig.harness.client, nil)
	handler := http.NewServeMux()
	v1 := v1API(listenerAPIAuth{brokers: listenerBrokerTokens(t, rig.broker), logger: logger, route: rig.v1Gate.route}, rig.v1Gate)
	handler.Handle("/v1", v1)
	handler.Handle("/v1/", v1)
	for _, hook := range hooks {
		handler.Handle(hook.path, rig.webhookGate)
	}
	rig.handler = handler
	return rig
}

// privateRigConfig is the hub's configuration: JetStream, user listener held to grant, admin to none.
func privateRigConfig(grant natsgrant.Permissions) string {
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	deny := ""
	if len(grant.PublishDeny) > 0 {
		deny = ", deny: [" + quoted(grant.PublishDeny) + "]"
	}
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: { publish: { allow: [%s]%s }, subscribe: { allow: [%s] } } }
    { user: admin, password: admin }
  ]
}
`, quoted(grant.Publish), deny, quoted(grant.Subscribe))
}

// privateRigUser is uri with user's credentials (its password is its name), set through net/url.
func privateRigUser(t *testing.T, uri, user string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %q: %v", uri, err)
	}
	parsed.User = url.UserPassword(user, user)
	return parsed.String()
}

// startView starts the view on the listener's client, once, and returns how long its first answer took.
func (r *privateRig) startView(t *testing.T) time.Duration {
	t.Helper()
	if r.viewStarted {
		return 0
	}
	r.viewStarted = true
	began := time.Now()
	r.view.start(r.harness.client)
	testwait.Receive(t, "the view's first answer of the bucket", r.view.answeredCh())
	return time.Since(began)
}

// firstAnswer is the view's first answer: its state then, and the hub's error that carried it.
func (r *privateRig) firstAnswer() (privateProjectsState, error) {
	r.view.mu.Lock()
	defer r.view.mu.Unlock()
	return r.view.first.state, r.view.first.err
}

// viewState is the view's state now.
func (r *privateRig) viewState() privateProjectsState {
	r.view.mu.Lock()
	defer r.view.mu.Unlock()
	return r.view.state
}

// awaitCurrent waits for the view to be current: a refused one at once, else at its next confirmation.
func (r *privateRig) awaitCurrent(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the view of the bucket to be current", r.view.current)
}

// awaitApplied waits until the view's copy has applied revision, a write's revision in the bucket.
func (r *privateRig) awaitApplied(t *testing.T, revision uint64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the view to apply revision %d of the bucket", revision), func() bool {
		r.view.mu.Lock()
		defer r.view.mu.Unlock()
		return r.view.applied >= revision
	})
}

// holdConfirmations makes each probe read the stream one past the copy, as a stalled watch, until release.
func (r *privateRig) holdConfirmations(t *testing.T) (release func()) {
	t.Helper()
	read := bus.KeyValue.ReadStreamState
	r.view.mu.Lock()
	r.view.readStream = func(kv bus.KeyValue, ctx context.Context) (bus.StreamState, error) {
		stream, err := read(kv, ctx)
		r.view.mu.Lock()
		stream.LastSeq = max(stream.LastSeq, r.view.applied) + 1
		r.view.mu.Unlock()
		return stream, err
	}
	r.view.mu.Unlock()
	return func() {
		r.view.mu.Lock()
		r.view.readStream = read
		r.view.mu.Unlock()
	}
}

// createBucket creates the bucket, empty, as Dispatch does before its first key, as the hub's own user.
func (r *privateRig) createBucket(t *testing.T) natsgo.KeyValue {
	t.Helper()
	return testnats.CreateKeyValueOn(t, r.admin, privatebucket.KeyValueConfig(1))
}

// bucket is the hub's own user's handle on the bucket, which must exist.
func (r *privateRig) bucket(t *testing.T) natsgo.KeyValue {
	t.Helper()
	kv, err := r.adminJS.KeyValue(privatebucket.Bucket)
	if err != nil {
		t.Fatalf("open the bucket %s as the hub's own user: %v", privatebucket.Bucket, err)
	}
	return kv
}

// putValue writes value at its key through privatebucket.Encode and returns the write's revision.
func (r *privateRig) putValue(t *testing.T, value privatebucket.Value) uint64 {
	t.Helper()
	data, err := privatebucket.Encode(value, r.admin.MaxPayload())
	if err != nil {
		t.Fatalf("encode the value of %s: %v", value.Key(), err)
	}
	return r.forgeValue(t, value.Key(), data)
}

// forgeValue writes data at key as it is, a value no encoder made, and returns the write's revision.
func (r *privateRig) forgeValue(t *testing.T, key string, data []byte) uint64 {
	t.Helper()
	revision, err := r.bucket(t).Put(key, data)
	if err != nil {
		t.Fatalf("write key %s of the bucket: %v", key, err)
	}
	return revision
}

// deleteKey deletes key from the bucket and returns the revision of its delete marker.
func (r *privateRig) deleteKey(t *testing.T, key string) uint64 {
	t.Helper()
	if err := r.bucket(t).Delete(key); err != nil {
		t.Fatalf("delete key %s of the bucket: %v", key, err)
	}
	info, err := r.adminJS.StreamInfo("KV_" + privatebucket.Bucket)
	if err != nil {
		t.Fatalf("read the bucket's stream after deleting %s: %v", key, err)
	}
	return info.State.LastSeq
}

// token is session's access token listing projects, for person, or, with person "", for a service.
func (r *privateRig) token(session, person string, projects ...string) string {
	answer := sessionAnswer(session, person, r.caller.JKT())
	switch {
	case person == "" && len(projects) > 0:
		answer = jobAnswer(session, ciphertoken.ProjectScopePublic, r.caller.JKT())
	case person == "":
		answer = serviceAnswer(session, "example-service", r.caller.JKT())
	}
	answer.Projects = slices.Sorted(slices.Values(projects))
	token := "access-token-of-" + session
	r.broker.Says(token, answer)
	return token
}

// namedToken is session's access token for person held to the one project (ProjectScopeNamed).
func (r *privateRig) namedToken(session, person, project string) string {
	answer := sessionAnswer(session, person, r.caller.JKT())
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{project}
	token := "named-token-of-" + session
	r.broker.Says(token, answer)
	return token
}

// call sends a request signed with token through the listener's gates, credential and routes.
func (r *privateRig) call(t *testing.T, method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, brokerTokenRequest(t, r.caller, method, path, token, body))
	return recorder
}

// post is call of a POST whose body is fields, encoded.
func (r *privateRig) post(t *testing.T, token, path string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", path, err)
	}
	return r.call(t, http.MethodPost, token, path, string(body))
}

// slackEvent posts a signed message event of channel to the Slack route; it returns its dedupe key.
func (r *privateRig) slackEvent(t *testing.T, channel, text string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	eventID := "Ev" + strconv.FormatInt(time.Now().UnixNano(), 36)
	body, err := json.Marshal(map[string]any{
		"type": "event_callback", "event_id": eventID, "team_id": privateRigSlackTeam,
		"event": map[string]any{"type": "message", "channel": channel, "user": "U0RIG", "text": text, "ts": "1700000000.000100"},
	})
	if err != nil {
		t.Fatalf("encode a Slack event: %v", err)
	}
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, slackDelivery(string(body)))
	return recorder, "slack." + eventID
}

// privateSession is a session the rig registered over /v1, its relay stand-in and its frames.
type privateSession struct {
	id, token string
	standIn   *sessionStandIn
	mu        sync.Mutex
	frames    []relayedFrame
}

// startSession starts session's relay stand-in and registers it under token over /v1 for topics.
func (r *privateRig) startSession(t *testing.T, token, session string, topics ...string) *privateSession {
	t.Helper()
	standIn := startSessionStandIn(t, r.adminURL, session, answerDone)
	if answer := r.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", topics...)); answer.Code != http.StatusOK {
		t.Fatalf("register %s following %v: status %d %s; want 200", session, topics, answer.Code, answer.Body.String())
	}
	return &privateSession{id: session, token: token, standIn: standIn}
}

// awaitFrame waits for the frame s took of the message whose event id is eventID and returns it.
func (s *privateSession) awaitFrame(t *testing.T, eventID string) relayedFrame {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	match := func(frame relayedFrame) bool { return frame.item.EventID == eventID }
	if index := slices.IndexFunc(s.frames, match); index >= 0 {
		return s.frames[index]
	}
	deadline := time.After(listenerWaitBound(t))
	for {
		select {
		case frame := <-s.standIn.frames:
			s.frames = append(s.frames, frame)
			if match(frame) {
				return frame
			}
		case <-deadline:
			t.Fatalf("session %s took no frame of event %s in the time it was given; it took %v", s.id, eventID, frameEvents(s.frames))
		}
	}
}

// envoySubject is the subject a frame names in its Envoy-Subject header (relayHeaderSubject).
func envoySubject(frame relayedFrame) string {
	return frame.msg.Header.Get(relayHeaderSubject)
}

// privateRigStored is one message the stream holds, with its sequence and its stored subject.
type privateRigStored struct {
	seq     uint64
	subject string
	item    contracts.Envelope
}

// lastSeq is the stream's last sequence now, the sequence a later storedSince reads past.
func (r *privateRig) lastSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := r.adminJS.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream %s: %v", bus.Stream, err)
	}
	return info.State.LastSeq
}

// storedSince is each message the stream holds past sequence after, with the subject it was stored on.
func (r *privateRig) storedSince(t *testing.T, after uint64) []privateRigStored {
	t.Helper()
	var stored []privateRigStored
	for seq := after + 1; seq <= r.lastSeq(t); seq++ {
		message, err := r.adminJS.GetMsg(bus.Stream, seq)
		if err != nil {
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				continue
			}
			t.Fatalf("read message %d of the stream %s: %v", seq, bus.Stream, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode message %d on %s: %v", seq, message.Subject, err)
		}
		stored = append(stored, privateRigStored{seq: seq, subject: message.Subject, item: item})
	}
	return stored
}

// awaitStored waits for a message match takes past sequence after (one stored off a route's answer).
func (r *privateRig) awaitStored(t *testing.T, after uint64, what string, match func(privateRigStored) bool) privateRigStored {
	t.Helper()
	return testwait.Until(t, what, func() (privateRigStored, bool) {
		for _, message := range r.storedSince(t, after) {
			if match(message) {
				return message, true
			}
		}
		return privateRigStored{}, false
	})
}

// subjectsOf is the stored subject of each message past sequence after whose envelope match takes.
func (r *privateRig) subjectsOf(t *testing.T, after uint64, match func(contracts.Envelope) bool) []string {
	t.Helper()
	var subjects []string
	for _, message := range r.storedSince(t, after) {
		if match(message.item) {
			subjects = append(subjects, message.subject)
		}
	}
	return subjects
}

// answerCode is the code of a /v1 error answer (listenerwire.APIError.Code), "" for none.
func answerCode(recorder *httptest.ResponseRecorder) string {
	var answer struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	return answer.Code
}
