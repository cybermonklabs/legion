package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// This file is the one proof that spans both services. Every other test of INFRA-249 exercises
// one of them: the listener's route against its own stores, or Dispatch against a stand-in
// listener. Here the real listener mux and the real Dispatch mux run together over one real NATS
// and one real Postgres, so "a mention reaches a session the listener's cache has not refilled"
// is observed end to end — at the agent's own endpoint — rather than inferred from two halves.
//
// It lives in package main because the listener's HTTP mux is built here (registerV1Routes,
// api.go) and no package outside cmd/listener can build it. So this file imports Dispatch, not
// the other way round.

const (
	// rigMachineID is the machine both listeners and every session in this file run on, as the
	// rest of the package's tests spell it: a session entry must carry this id for this
	// machine's listener to relay it.
	rigMachineID = "test-machine"
	// rigHuman is the person who writes the comments and sends the broadcasts here: a Dispatch
	// write carries a human's login, and this one is recorded as having signed in.
	rigHuman = "alice"
	// rigUserHeader is the header the test identity reads that login from, and rigAgentToken the
	// shared bearer a session's own write carries (DISPATCH_AGENT_TOKEN).
	rigUserHeader = identity.UserHeader
	rigAgentToken = "agent-token"
	// rigDeliveryMode is the targeted delivery mode every mention and broadcast here asks for,
	// and one every session in this file advertises: resolution, not capability, is under test.
	rigDeliveryMode = "steer"
	// dispatchRigAgentWait is the delivery listener's agent wait (ENVOY_UNPLACEABLE_RETRY_WINDOW):
	// a copy for a session with no record waits this long before its wake is reported.
	dispatchRigAgentWait = 2 * time.Second
)

// dispatchRig is the pair of services one test here drives.
type dispatchRig struct {
	// warm is the listener the sessions register through. Put is write-through, so its cache
	// holds every session this rig registers, and its delivery loop is the one that pushes
	// their frames — the listener process the agents are talking to.
	warm *listenerDeps
	// cold is the listener Dispatch asks. Its session cache stopped following the bucket before
	// any of these sessions registered (trailingListeners), which is the state a listener is in
	// while its cache refills after the session bucket was recreated, and the state it is in for
	// the moment after another listener registered a session. Asking it is therefore asking with
	// a cold cache while the record is in the bucket.
	cold *listenerDeps
	// dispatch is the real Dispatch /api/v1 mux, its EnvoyURL the cold listener's and its
	// publisher the rig's bus, on which it queues a targeted message for a session no store of
	// the listener's holds.
	dispatch http.Handler
	database *dispatchstore.Store
	// deliveryLog is the warm listener's delivery log, which a test reads for the lines its
	// delivery of a copy writes.
	deliveryLog *cmdtest.LockedBuffer
}

// newDispatchRig builds both services: one NATS, two listeners over it, the cold one served over
// HTTP, one migrated Postgres with the person who writes, and Dispatch pointed at the cold
// listener, publishing on the rig's NATS.
func newDispatchRig(t *testing.T) *dispatchRig {
	t.Helper()
	warm, cold := trailingListeners(t)
	deliveryLog := startListenerDelivery(t, warm)

	mux := http.NewServeMux()
	registerV1Routes(mux, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	listener := httptest.NewServer(mux)
	t.Cleanup(listener.Close)

	rig := &dispatchRig{warm: warm, cold: cold, database: migratedDispatchDatabase(t), deliveryLog: deliveryLog}
	rig.dispatch = queueingDispatchMux(t, rig.database, listener.URL, warm.client)
	return rig
}

// listenerRigLogger writes the listener's own log lines into the test's output, but only when the
// test fails: a passing cross-service test would otherwise print a delivery log nobody reads.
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
// Dispatch publishes through /v1/messages/send is then relayed to the session's own consumer
// exactly as the listener relays it, so a delivery is observed where the agent would receive it
// rather than in a log line. It answers the delivery log, for a test that reads its lines.
func startListenerDelivery(t *testing.T, d *listenerDeps) *cmdtest.LockedBuffer {
	t.Helper()
	dedupeCache := dedupe.New(10 * time.Minute)
	attemptCache := dedupe.New(5 * time.Minute)
	t.Cleanup(dedupeCache.Stop)
	t.Cleanup(attemptCache.Stop)
	met := metrics.New()
	logger, logs := listenerRigLog(t, "delivery listener")
	config := listenerDeliveryHandlerConfig{
		client:      d.client,
		forwardRole: startRoleForward(d.client),
		registry:    d.registry,
		sessions:    d.sessions,
		machineID:   rigMachineID,
		// The delivery config resolves the entry from its own sessions field and hands it to
		// session.Resolve, which holds no registry of its own (INFRA-141).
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
		// The listener's clock, and its dead letter's and expiry notice's publishes, as main.go sets them.
		now:                 time.Now,
		publishDeadLetter:   d.client.PublishStoredAs,
		publishExpiryNotice: d.client.PublishKeptCopyExpiry,
		keepPublish:         d.client.PublishStoredAck,
		// Whether the rig's NATS user holds the session consumers' calls: the answer of the
		// session delivery opened below, set there as main.go sets it.
		consumerGrant: &consumerGrantAnswer{},
		// The view of envoy_private_projects of a listener over no bucket of its own.
		privateProjects: allPublicView(),
	}
	// The role lane's forwards run off the handler, as main.go wires them (wireRoleForwarder).
	config = wireTestRoleForwarder(t, config)
	// The connection carries the threshold the listener's own windows derive, as main opens it
	// (inactiveThresholdFor): nothing here waits one out, but no rig creates a consumer under a
	// threshold the deployment would not.
	delivery, err := connectSessionDelivery([]string{testnats.URL(t)},
		inactiveThresholdFor(d.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval), d.client, config.privateProjects, config.logger)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	config.consumerGrant.set(delivery.holdsConsumerGrant)
	relays, err := startSessionRelays(delivery, config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		relays.stop(ctx)
	})
	// This listener holds the machine's durable binding, which is what makes it relay the
	// sessions it registered (sessionRelays.setOwned).
	relays.setOwned(true)
	d.consumers = delivery
	subscription, err := startListenerSubscription(
		d.client, "listener-dispatch-"+id.New(), jetStreamDeliveryHandler(config))
	if err != nil {
		t.Fatalf("bind the listener's durable consumer: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	return logs
}

// migratedDispatchDatabase is a Dispatch store on an empty database of this test's own carrying
// every migration (Dispatch's storetest.Open), with the person whose writes the tests make
// recorded. It is storetest's rather than internal/testpg's, which starts a container when
// DISPATCH_TEST_DATABASE_URL is unset: testpg links testcontainers-go, whose package init reads
// every process on the machine, and this test binary starts itself as the listener
// (start_credential_wait_test.go's startListenerChild), so every such start would pay that init.
// Without the variable the row skips, as every Postgres-backed Dispatch test does, and its skip
// says what to set; CI's envoy-go-race job sets it for the step that runs this package.
func migratedDispatchDatabase(t *testing.T) *dispatchstore.Store {
	t.Helper()
	if os.Getenv(dispatchstoretest.DatabaseURLEnv) == "" {
		t.Skip(dispatchstoretest.DatabaseURLEnv + " is unset, so this row has no Postgres for Dispatch's store: set it to a Postgres server's admin URL, such as postgres://postgres:<password>@127.0.0.1:5432/postgres?sslmode=disable, as .github/workflows/ci-job-envoy-go-race.yaml does")
	}
	ctx := context.Background()
	database := dispatchstoretest.Open(t)
	people := dispatchstore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, rigHuman); err != nil {
		t.Fatalf("record %s as having signed in: %v", rigHuman, err)
	}
	return database
}

// dispatchMux is the real Dispatch API, built the way cmd/dispatch builds it, with the listener
// under test as its ENVOY_URL and no bus to queue a targeted message on.
func dispatchMux(t *testing.T, database *dispatchstore.Store, envoyURL string) http.Handler {
	t.Helper()
	return queueingDispatchMux(t, database, envoyURL, nil)
}

// queueingDispatchMux is dispatchMux queueing a person's targeted message for a session no store
// of the listener's holds through publisher, as cmd/dispatch queues it through its NATS client.
// A nil publisher is the deployment with no NATS, which queues none.
func queueingDispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client,
) http.Handler {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := dispatchstore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	// The test shuts the document service NewDeps requires down: an issue's spec schedules a
	// settlement, and a service nobody ended would still be warming that document after the
	// database pool had closed.
	documents := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: caller,
		Origins:  text.NewOrigins("https://dispatch.example"),
		Settle:   20 * time.Millisecond,
	})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	request, system := dispatchStores(t, database)
	input := dispatchapi.DepsInput{
		Store:       request,
		System:      system,
		Identity:    caller,
		AgentTokens: tokens,
		ServerURL:   "https://dispatch.example",
		EnvoyURL:    envoyURL,
		Docs:        documents,
		Events:      broker,
	}
	// Only a client that is there goes in the interface: a nil *bus.Client in it would read as a
	// publisher.
	if publisher != nil {
		input.AgentPublisher = publisher
	}
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// The wait returns once the server's lifetime, t.Context(), is cancelled, which it is just
	// before the cleanups run, and it must finish before the database pool closes — the cleanup
	// registered first, so the one registered here runs first.
	t.Cleanup(dispatchapi.Register(mux, t.Context(), deps).Wait)
	return mux
}

// rigSession is a registered session on consumer delivery, with a stand-in of its own on the
// session's relay subject: the NATS consumer a plugin holds, which records every frame the
// listener relays to it (startSessionStandIn, session_relay_test.go).
type rigSession struct {
	id      string
	title   string
	standIn *sessionStandIn
}

// registerSession registers sessionID against the warm listener, on consumer delivery with a
// stand-in taking its frames, and checks that the listener Dispatch asks has not seen it: a rig
// whose cold cache already held the session would prove nothing.
func (rig *dispatchRig) registerSession(t *testing.T, sessionID, title string) *rigSession {
	t.Helper()
	standIn := startSessionStandIn(t, testnats.URL(t), sessionID, answerDone)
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
	if recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d %s", sessionID, recorder.Code, recorder.Body.String())
	}
	var answer struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s's registration answer %s: %v", sessionID, recorder.Body.String(), err)
	}
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("%s registered on delivery %s, want the consumer's: nothing would reach its stand-in", sessionID, recorder.Body.String())
	}
	if _, err := rig.cold.sessions.Get(sessionID); err == nil {
		t.Fatalf("the listener Dispatch asks already holds %s, so its read-through is not under test",
			sessionID)
	}
	return &rigSession{id: sessionID, title: title, standIn: standIn}
}

// endSession removes a session from the bucket, as its plugin does when the agent stops. Nothing
// is left for any listener to read.
func (rig *dispatchRig) endSession(t *testing.T, sessionID string) {
	t.Helper()
	if err := rig.warm.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("end %s: %v", sessionID, err)
	}
}

// awaitFrame waits for the next frame the listener relayed to this session, as the envelope its
// consumer carried.
func (s *rigSession) awaitFrame(t *testing.T) string {
	t.Helper()
	select {
	case frame := <-s.standIn.frames:
		return string(frame.msg.Data)
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("no frame reached %s's own consumer", s.id)
		return ""
	}
}

// noFrame reports that nothing reached this session's consumer in the window a frame would have.
func (s *rigSession) noFrame(t *testing.T) {
	t.Helper()
	select {
	case frame := <-s.standIn.frames:
		t.Fatalf("%s received %s, want nothing", s.id, frame.item.EventID)
	case <-time.After(500 * time.Millisecond):
	}
}

// asHuman makes one Dispatch request as the person who signed in: a comment and a broadcast carry
// a human's identity.
func (rig *dispatchRig) asHuman(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, rigUserHeader, rigHuman)
}

// asSession makes one Dispatch request as an agent bearer, the identity `dispatch claim` carries;
// the session it acts as is named in the body's actor.
func (rig *dispatchRig) asSession(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
}

func (rig *dispatchRig) request(
	t *testing.T, method, target string, body any, header, value string,
) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the %s %s body: %v", method, target, err)
		}
		data = encoded
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(header, value)
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, request)
	return recorder
}

// issueKey creates the project, once, and an issue to hang a comment or a claim on.
func (rig *dispatchRig) issueKey(t *testing.T, title string) string {
	t.Helper()
	project := rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	})
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": title,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeRigBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

// broadcastRows counts the broadcasts the database holds, so a test can say that a refused send
// wrote nothing.
func (rig *dispatchRig) broadcastRows(t *testing.T) int {
	t.Helper()
	var rows int
	count := `select count(*) from broadcasts`
	if err := rig.database.Pool.QueryRow(context.Background(), count).Scan(&rows); err != nil {
		t.Fatalf("count the broadcasts: %v", err)
	}
	return rows
}

func decodeRigBody[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return value
}

// rigDelivery is one mention's attempt row, as the comment's read answers it.
type rigDelivery struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
}

type rigComment struct {
	ID         string        `json:"id"`
	Deliveries []rigDelivery `json:"deliveries"`
}

type rigBroadcast struct {
	ID         string `json:"id"`
	Recipients []struct {
		SessionID string `json:"session_id"`
		Message   struct {
			Deliveries []rigDelivery `json:"deliveries"`
		} `json:"message"`
	} `json:"recipients"`
	Excluded []struct {
		SessionID string `json:"session_id"`
		Reason    string `json:"reason"`
	} `json:"excluded"`
}

// awaitBroadcastDeliveries reads the broadcast back until every recipient's attempt has settled.
// A send answers as soon as its messages are committed and delivers behind the request, on the
// server's lifetime, so a test that returned with a delivery still in flight would have that
// work cancelled by its own t.Context() rather than finished.
func (rig *dispatchRig) awaitBroadcastDeliveries(t *testing.T, broadcastID string) {
	t.Helper()
	deadline := time.Now().Add(listenerWaitBound(t))
	for {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/broadcasts/"+broadcastID, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the broadcast: status=%d body=%s", read.Code, read.Body.String())
		}
		stored := decodeRigBody[rigBroadcast](t, read)
		settled := len(stored.Recipients) > 0
		for _, recipient := range stored.Recipients {
			if len(recipient.Message.Deliveries) == 0 ||
				recipient.Message.Deliveries[0].State == "pending" {
				settled = false
			}
		}
		if settled {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("recipients still without a settled attempt: %#v", stored.Recipients)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type rigFailure struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// mention posts one comment mentioning sessionID and returns its mention's attempt once settled.
// The create answers with the attempt pending and the mention sender settles it after that, on
// the server's lifetime, so the comment is read back until the attempt carries its outcome.
func (rig *dispatchRig) mention(t *testing.T, issueKey, sessionID, body string) rigDelivery {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":     body,
		"delivery": rigDeliveryMode,
		"mentions": []map[string]any{{"target": "session:" + sessionID}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("comment mentioning %s: status=%d body=%s",
			sessionID, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	deadline := time.Now().Add(listenerWaitBound(t))
	for {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/comments/"+comment.ID, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the comment: status=%d body=%s", read.Code, read.Body.String())
		}
		stored := decodeRigBody[struct {
			Comment rigComment `json:"comment"`
		}](t, read).Comment
		if len(stored.Deliveries) != 1 {
			t.Fatalf("the comment's deliveries = %#v, want the one mention's attempt", stored.Deliveries)
		}
		if stored.Deliveries[0].State != "pending" {
			return stored.Deliveries[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the mention's attempt is still pending: %#v", stored.Deliveries[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A person mentions a session the listener Dispatch asks has not refilled into its cache. Before
// this change Dispatch answered "is this session live?" by fetching every live session (GET
// /v1/sessions), which is that one listener process's in-memory cache: the working session was
// simply absent from the list, so the mention was refused "no live session ses_planner", the
// frame was never published, and the attempt row recorded that failure. Now the question is asked
// about the one session by id, against a route that reads the session store, and the frame
// arrives at the agent's own endpoint.
func TestDispatchMentionResolvesASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	key := rig.issueKey(t, "A mention while the cache refills")

	attempt := rig.mention(t, key, planner.id, "Please take this one.")
	if attempt.State != "sent" || attempt.Error != nil ||
		attempt.SessionID == nil || *attempt.SessionID != planner.id {
		t.Fatalf("the mention's attempt = %#v, want it sent to %s with no failure", attempt, planner.id)
	}
	if frame := planner.awaitFrame(t); !strings.Contains(frame, "Please take this one.") {
		t.Fatalf("the frame %s received = %q, want the comment's body", planner.id, frame)
	}
}

// A human broadcasts to two sessions the listener Dispatch asks has not refilled into its cache.
// Before this change the send judged the whole selection against that listener's live list, so
// both were excluded "no live session" and the message the human composed for them was dropped.
// Now each selected session is read by id against the session store, so both are recipients and
// both frames arrive.
func TestDispatchBroadcastResolvesSessionsTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")

	response := rig.asHuman(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body":        "Stand down and report status.",
		"delivery":    rigDeliveryMode,
		"session_ids": []string{planner.id, tester.id},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast to two sessions the cache has not refilled: status=%d body=%s",
			response.Code, response.Body.String())
	}
	created := decodeRigBody[rigBroadcast](t, response)
	if len(created.Recipients) != 2 || len(created.Excluded) != 0 {
		t.Fatalf("the broadcast = %#v, want both sessions as recipients and nothing excluded", created)
	}
	recipients := map[string]bool{}
	for _, recipient := range created.Recipients {
		recipients[recipient.SessionID] = true
	}
	if !recipients[planner.id] || !recipients[tester.id] {
		t.Fatalf("recipients = %#v, want %s and %s", created.Recipients, planner.id, tester.id)
	}
	for _, live := range []*rigSession{planner, tester} {
		if frame := live.awaitFrame(t); !strings.Contains(frame, "Stand down and report status.") {
			t.Fatalf("the frame %s received = %q, want the broadcast's body", live.id, frame)
		}
	}
	rig.awaitBroadcastDeliveries(t, created.ID)
}

// A read of a session's record that never answers says nothing about whether that session is
// working, and the two routes that could act on it must say so rather than invent an absence.
// Before this change both asked for the live list: a listener that could not answer it at all
// left Dispatch with no rows, which is indistinguishable from every session having ended, so the
// broadcast would have been written with both recipients excluded "no live session" — frozen
// under its idempotency key, where no retry of the human's could ever reach them — and the
// mention's attempt would have recorded that same wording.
func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")
	key := rig.issueKey(t, "A mention while the bucket cannot be read")
	stallSessionReads(t, rig.cold.sessions)

	response := rig.asHuman(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body":        "Stand down and report status.",
		"delivery":    rigDeliveryMode,
		"session_ids": []string{planner.id, tester.id},
	})
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("broadcast while the session bucket cannot be read: status=%d body=%s, want 503",
			response.Code, response.Body.String())
	}
	if failure := decodeRigBody[rigFailure](t, response); failure.Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("the refusal = %#v, want ENVOY_UNAVAILABLE", failure)
	}
	if rows := rig.broadcastRows(t); rows != 0 {
		t.Fatalf("%d broadcasts were written, want none: a send whose reads did not answer commits nothing",
			rows)
	}
	planner.noFrame(t)
	tester.noFrame(t)

	attempt := rig.mention(t, key, planner.id, "Please take this one.")
	if attempt.State != "failed" || attempt.Error == nil {
		t.Fatalf("the mention's attempt = %#v, want it failed with a recorded cause", attempt)
	}
	// "no live session <id>" (contracts.NoLiveSession, then the id) and anything starting with it
	// alike: that prefix is the contract comment_delivery.go classifies a gone session on, and the
	// dashboard prints verbatim.
	if strings.HasPrefix(*attempt.Error, contracts.NoLiveSession+" ") {
		t.Fatalf("the mention recorded %q, which Dispatch and the dashboard read as a session that has ended",
			*attempt.Error)
	}
}

// An issue's claim is the one thing that says two sessions never work the same issue. Before this
// change Dispatch judged its holder against the listener's live list, so a working session whose
// cache entry was still being refilled read as gone and its issue was handed to the next agent
// that asked — with no force flag, and with nothing to undo it once both had started. The holder
// is now read by id against the session store, so only a holder the store has no record of is
// taken over. Both sides are here: the cache that has not refilled keeps its holder's claim, and
// the session that genuinely ended loses it.
func TestDispatchRefusesAClaimTakeoverWhileTheCacheRefills(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	holder := rig.registerSession(t, "ses_holder", "Implementer")
	contender := rig.registerSession(t, "ses_contender", "Second agent")
	working := rig.issueKey(t, "Work a refilling cache must not hand over")

	// Claiming a free issue judges nobody, so the holder takes it without any read: the cold
	// cache is still cold when the contender's claim asks about it.
	if claimed := rig.claim(t, working, holder); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s",
			holder.id, working, claimed.Code, claimed.Body.String())
	}

	contested := rig.claim(t, working, contender)
	if contested.Code != http.StatusConflict {
		t.Fatalf("a takeover from a holder the cache has not refilled: status=%d body=%s, want 409",
			contested.Code, contested.Body.String())
	}
	refusal := decodeRigBody[rigFailure](t, contested)
	if refusal.Code != "ISSUE_CLAIMED" ||
		!strings.Contains(refusal.Error, holder.id) || !strings.Contains(refusal.Error, holder.title) {
		t.Fatalf("the refusal = %#v, want ISSUE_CLAIMED naming %s and the title its record carries",
			refusal, holder.id)
	}

	// The other side: a holder whose record the session bucket no longer has is gone, and its
	// issue is free for any agent to take.
	ended := rig.registerSession(t, "ses_ended", "Agent that stopped")
	abandoned := rig.issueKey(t, "Work a session that stopped leaves behind")
	if claimed := rig.claim(t, abandoned, ended); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s",
			ended.id, abandoned, claimed.Code, claimed.Body.String())
	}
	rig.endSession(t, ended.id)

	takeover := rig.claim(t, abandoned, contender)
	if takeover.Code != http.StatusOK {
		t.Fatalf("a takeover from a holder the bucket has lost: status=%d body=%s, want it granted",
			takeover.Code, takeover.Body.String())
	}
	took := decodeRigBody[struct {
		Claim *struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
		} `json:"claim"`
	}](t, takeover)
	if took.Claim == nil || took.Claim.Actor.ID != contender.id {
		t.Fatalf("%s now holds %s: %#v", contender.id, abandoned, took.Claim)
	}
}

// claim posts the claim `dispatch claim` posts: the session acting, named from the host's own
// runtime, with the title it is running under.
func (rig *dispatchRig) claim(
	t *testing.T, key string, live *rigSession,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.asSession(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": map[string]any{
			"kind":   "session",
			"id":     live.id,
			"origin": map[string]any{"session_title": live.title},
		},
	})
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

// A person's targeted message to a session that neither the listener's registry nor its
// known-session store holds is queued, not failed: Dispatch stores on the session's own subject
// the envelope the listener's send route would have stored. That makes Dispatch a writer of the
// session's agent subject, and the listener decides that copy as it decides any other there
// (session.HandleAgentMessage): it finds no record, waits once for its agent wait, and then
// reports one agent wake, which brings a released pod back. It never acknowledges the copy in
// silence, and it logs no deferral, give-up or failure. The session that registers again under
// that id is then handed the copy by its consumer. Two sessions take that path here: a released
// Legion role's, whose interest row still names the listener it registered through until the
// reaper's pass, and one that no interest row names. An attempt that failed "no live session"
// would store nothing and wake nothing, and the person would have to send the message again once
// the pod is back (#4088).
func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newDispatchRig(t)
	wakes, err := rig.warm.client.Conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	t.Cleanup(func() { _ = wakes.Unsubscribe() })
	if err := rig.warm.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the wake subscription: %v", err)
	}

	// Both cases run in the rig's own test, not in subtests: a subtest's connections get a NATS
	// account of their own (testnats.URL), so the stand-in registerSession starts there would hear
	// nothing the rig's listener relays.
	for _, tc := range []struct {
		session string
		row     bool
	}{
		// A session that no interest row names: each listener decides the copy from its own durable.
		{session: "ses_unknown", row: false},
		// A released Legion role's session, whose interest row names this listener.
		{session: "ses_released", row: true},
	} {
		subject := contracts.LegacyAgentSubject(tc.session)
		if tc.row {
			if _, err := rig.warm.registry.Upsert(store.Interest{SessionID: tc.session, MachineID: rigMachineID}, []string{subject}); err != nil {
				t.Fatalf("register %s's interest naming this listener: %v", tc.session, err)
			}
		}

		response := rig.asHuman(t, http.MethodPost, "/api/v1/agents/"+tc.session+"/messages", map[string]any{
			"body": "Pick the release back up.", "delivery": rigDeliveryMode,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("message %s: status=%d body=%s", tc.session, response.Code, response.Body.String())
		}
		message := decodeRigBody[struct {
			ID         string        `json:"id"`
			Deliveries []rigDelivery `json:"deliveries"`
		}](t, response)
		if len(message.Deliveries) != 1 || message.Deliveries[0].State != "queued" || message.Deliveries[0].Error != nil ||
			message.Deliveries[0].SessionID == nil || *message.Deliveries[0].SessionID != tc.session {
			t.Fatalf("the message's attempt = %#v, want it queued for %s with no failure", message.Deliveries, tc.session)
		}

		stored, err := rig.warm.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the copy stored on %s: %v", subject, err)
		}
		var queued contracts.Envelope
		if err := json.Unmarshal(stored.Data, &queued); err != nil {
			t.Fatalf("decode the stored copy %s: %v", stored.Data, err)
		}
		if queued.Topic != subject || queued.Source != "dispatch" ||
			queued.DedupeKey != contracts.AgentSendDedupeKey(tc.session, message.ID+":"+rigDeliveryMode) ||
			queued.PayloadSummary != "Pick the release back up." || !strings.Contains(queued.Payload, message.ID) {
			t.Fatalf("the stored copy = %#v, want message %s from dispatch under its send's key, its frame as payload", queued, message.ID)
		}

		waitFor(t, "the listener to report the wake of "+tc.session, func() bool {
			return len(recordsFor(deliveryRecords(t, rig.deliveryLog.String(), "listener agent wake reported"), tc.session)) > 0
		})
		if waited := time.Since(stored.Time); waited < dispatchRigAgentWait {
			t.Errorf("the wake of %s was reported %s after the copy was stored, want at least the agent wait of %s: the copy waits once first",
				tc.session, waited, dispatchRigAgentWait)
		}
		logs := rig.deliveryLog.String()
		if reports := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), tc.session); len(reports) != 1 ||
			reports[0].Level != "INFO" || reports[0].EventID != queued.EventID || reports[0].Topic != subject {
			t.Fatalf("want one INFO wake line for the queued copy %s on %s, got %#v:\n%s", queued.EventID, subject, reports, logs)
		}
		requireEventLines(t, "the listener's delivery log", logs, queued.EventID, aloneEventLines...)
		if got := agentWakesFor(t, wakes, tc.session, 5*time.Second, time.Second); got != 1 {
			t.Fatalf("%d agent wake reports for %s, want one:\n%s", got, tc.session, logs)
		}

		returned := rig.registerSession(t, tc.session, "Released planner")
		var handed contracts.Envelope
		if frame := returned.awaitFrame(t); json.Unmarshal([]byte(frame), &handed) != nil || handed.EventID != queued.EventID {
			t.Fatalf("the session %s that came back was handed %q, want the queued copy %s", tc.session, frame, queued.EventID)
		}
	}
}

// dispatchStores is the twin of the Dispatch API package's testDeps: database's request store
// (storetest.Request), whose statements run as dispatch_app under the viewer each request
// resolves, as the API's routes run in production, and database itself, the system store the
// work before the viewer and the API's own work run on.
func dispatchStores(t testing.TB, database *dispatchstore.Store) (request, system *dispatchstore.Store) {
	t.Helper()
	return dispatchstoretest.Request(t, database), database
}
