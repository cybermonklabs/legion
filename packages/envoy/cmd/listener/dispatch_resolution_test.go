package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAParentSubscriptionRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	dispatch, broker, background := dispatchMux(t, database, "", nil, nil, nil)
	call := func(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set(rigUserHeader, rigHuman)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		dispatch.ServeHTTP(response, request)
		requireStatus(t, response, status, method+" "+path)
		return response
	}
	for _, project := range []string{"ALPHA", "PRIV"} {
		call(t, http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":%q}`, project, project), http.StatusCreated)
	}
	create := func(project, title, parent string) string {
		body := fmt.Sprintf(`{"project":%q,"title":%q,"parent":%q,"force":true}`, project, title, parent)
		response := call(t, http.MethodPost, "/api/v1/issues", body, http.StatusCreated)
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.NewDecoder(response.Body).Decode(&issue); err != nil || issue.Key == "" {
			t.Fatalf("read key of %q: %q, %v", title, issue.Key, err)
		}
		return issue.Key
	}
	parent := create("ALPHA", "Parent issue", "")
	nextParent := create("ALPHA", "Another parent issue", "")
	child := create("PRIV", "Child issue", parent)
	if result, err := database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("make the child's project private in Dispatch: %v (%v)", result, err)
	}
	rig.makePrivate(t, "PRIV")

	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	markerSubject := contracts.DispatchIssueSubject("ALPHA", parent, "issue.marker")
	topics := []string{
		contracts.DispatchIssueSubject("ALPHA", parent, "child.>"),
		contracts.DispatchIssueSubject("ALPHA", nextParent, "child.>"),
		markerSubject,
	}
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topics...), http.StatusOK, "parent-only subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topics...), http.StatusOK, "subscription with both projects")
	runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, background.RelayIntent)

	for _, row := range []struct {
		name, write, status string
		want                map[string]string
	}{
		{"status", `{"status":"in_progress"}`, "in_progress", map[string]string{parent: "child.status"}},
		{"unlink", `{"parent":null}`, "", map[string]string{parent: "child.removed"}},
		{"link", fmt.Sprintf(`{"parent":%q}`, parent), "", map[string]string{parent: "child.added"}},
		{"move", fmt.Sprintf(`{"parent":%q}`, nextParent), "", map[string]string{parent: "child.removed", nextParent: "child.added"}},
		{"close", `{"status":"done"}`, "done", map[string]string{nextParent: "child.status"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			call(t, http.MethodPatch, "/api/v1/issues/"+child, row.write, http.StatusOK)
			seen := make(map[string]string, len(row.want))
			published := make(map[string]int64, len(row.want))
			for len(seen) < len(row.want) {
				frame := testwait.Receive(t, "an authorized child event", allowed.frames)
				var event struct {
					ID       int64  `json:"id"`
					IssueKey string `json:"issue_key"`
					Type     string `json:"type"`
					Payload  struct {
						ChildKey string `json:"child_key"`
						To       string `json:"to"`
					} `json:"payload"`
				}
				if err := json.Unmarshal([]byte(frame.item.Payload), &event); err != nil {
					t.Fatalf("decode parent event: %v", err)
				}
				if want := row.want[event.IssueKey]; want == "" || want != event.Type || event.ID == 0 ||
					event.Payload.ChildKey != child || event.Payload.To != row.status ||
					(seen[event.IssueKey] != "" && seen[event.IssueKey] != frame.item.EventID) {
					t.Fatalf("subscriber naming both projects received %s; want one %v naming %s with status %q",
						frame.item.Payload, row.want, child, row.status)
				}
				seen[event.IssueKey] = frame.item.EventID
				published[frame.item.EventID] = event.ID
			}
			// Both forms of the owner's topic must be published before the marker is stored.
			for _, id := range published {
				testwait.Until(t, fmt.Sprintf("outbox publication of event %d on all subjects", id), func() (bool, bool) {
					done := publishedEventAt(t, database, id) != nil
					return done, done
				})
			}
			marker, _ := rig.storeEvent(t, markerSubject)
			for {
				frame := testwait.Receive(t, "a parent-only frame up to the marker", limited.frames)
				if frame.item.EventID == marker.EventID {
					break
				}
				if _, wasPublished := published[frame.item.EventID]; wasPublished {
					t.Errorf("parent-only subscriber received child event %s: %s", frame.item.EventID, frame.item.Payload)
				}
				if strings.Contains(frame.item.Payload, child) || (row.status != "" && strings.Contains(frame.item.Payload, fmt.Sprintf("%q", row.status))) {
					t.Errorf("parent-only subscriber received private child data: %s", frame.item.Payload)
				}
			}
			for {
				frame := testwait.Receive(t, "an authorized frame up to the marker", allowed.frames)
				if frame.item.EventID == marker.EventID {
					break
				}
				if _, known := published[frame.item.EventID]; !known {
					t.Fatalf("unexpected frame before the marker: %+v", frame.item)
				}
			}
		})
	}
}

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
	// dispatchRigAgentWait is the delivery listener's agent wait (ENVOY_UNPLACEABLE_RETRY_WINDOW,
	// a minute in production): a copy for a session with no record waits this long before its wake
	// is reported. The wait is the NATS server's redelivery delay (NakWithDelay), which no clock of
	// this module reaches, so the rig passes a short one; a row reads it only as a lower bound of
	// when the wake is stored, which a slow machine can only make later.
	dispatchRigAgentWait = 200 * time.Millisecond
	// rigTakeoverWindow is the listener take-over window of every rig's Dispatch whose API runs on
	// a fake (DepsInput.ListenerTakeoverWindow, newDispatchRigOn): so short that the relay's first
	// "no live session" answer settles the attempt. The relay judges the window on the API's clock
	// (relayNow) from the first try the database stamped (delivery_intents.first_tried_at), and a
	// fake that stands still never reaches the end of production's twelve seconds; the window
	// itself is the relay's, proven in internal/dispatch/api.
	rigTakeoverWindow = time.Millisecond
)

// rigClockSteps are the spans past its present that a rig's fake clock is moved by
// (dispatchRig.step), each the bound one wait of the rig's arms on it: the cold listener's bound
// on one read of a session (roleHolderReadTimeout). A listener call's window, Dispatch's bound on
// one HTTP call to the listener (contracts.ListenerCallTimeout, 5 s), is not one of them, so no
// move ends a call Dispatch has in flight: the listener's own answer ends each. The relay's pauses
// between the tries of a send are none either: the outbox runs on the real clock
// (relayIntentsBeside).
var rigClockSteps = []time.Duration{roleHolderReadTimeout}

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
	// clock is the fake Dispatch's bounds and pauses run on when a test gave the rig one
	// (newDispatchRigOn), and the cold listener's too with rigClock.cold, which the test moves
	// (step); nil for a rig whose Dispatch runs on the real clock.
	clock *clocktest.Fake
	// sessionClock is the clock both listeners' session registries stamp each registration with
	// and judge each session's state by (trailingListenersOn), and both listeners' routes bound
	// their own work on (stillRouteListeners) unless a test gave the cold listener the rig's
	// clock: a fake that stands at the moment the rig was built until a row moves it. A row that
	// writes a registration into the session bucket itself stamps it from here.
	sessionClock *clocktest.Fake
}

// rigClock is the fake a rig runs its bounds on (newDispatchRigOn), as one machine's clock:
// Dispatch's bounds and pauses (DepsInput.Clock), and, with cold set, the bounds the cold listener
// holds in its own process too (listenerDeps.clock). The test moves it (dispatchRig.step).
type rigClock struct {
	fake *clocktest.Fake
	cold bool
}

// newDispatchRig builds both services: one NATS, two listeners over it, the cold one served over
// HTTP behind the API auth of a listener that names Dispatch's principal (dispatchsListener), one
// migrated Postgres with the person who writes, and Dispatch pointed at the cold listener on its
// own identity, publishing on the rig's NATS. Dispatch's bounds run on the real clock, and the
// listeners' routes on the rig's still session clock (stillRouteListeners).
func newDispatchRig(t *testing.T) *dispatchRig {
	t.Helper()
	return newDispatchRigOn(t, rigClock{})
}

// newDispatchRigOn is newDispatchRig with the bounds on clocked's fake: Dispatch's, and the cold
// listener's with clocked.cold, set before either serves a request.
func newDispatchRigOn(t *testing.T, clocked rigClock) *dispatchRig {
	t.Helper()
	warm, cold, sessionClock := stillRouteListeners(t)
	deliveryLog := startListenerDelivery(t, warm)
	var dispatchClock clock.Clock
	if clocked.fake != nil {
		dispatchClock = clocked.fake
		if clocked.cold {
			cold.clock = clocked.fake
		}
	}

	mux := http.NewServeMux()
	registerV1Routes(mux, cold, rigMachineID, listenerRigLogger(t, "cold listener"))
	routes, tokenFile := dispatchsListener(t, cold, mux)
	listener := httptest.NewServer(routes)
	t.Cleanup(listener.Close)

	rig := &dispatchRig{warm: warm, cold: cold, database: migratedDispatchDatabase(t), deliveryLog: deliveryLog, clock: clocked.fake, sessionClock: sessionClock}
	rig.dispatch = queueingDispatchMux(t, rig.database, listener.URL, warm.client, dispatchClock, func(input *dispatchapi.DepsInput) {
		presentAccountToken(input, tokenFile)
		if clocked.fake != nil {
			input.ListenerTakeoverWindow = rigTakeoverWindow
		}
	})
	return rig
}

// stillRouteListeners is trailingListenersOn on a fake session clock of its own, with both
// listeners' routes on that clock too (onStillClock), and so the warm one's registration consumer
// calls once its delivery starts (startListenerDelivery): a fake that stands where it was made
// until a row moves it, so no budget or read bound a route times on that clock ends a request
// because the machine is slow, the send route's budget (listenerSendRequestBudget) and the publish
// route's role delivery window (publishDeliveryWindow) among them. A bound a route times on the
// wall clock (GET /v1/sessions' read bound) runs as it does in production. A row
// that asserts one of the bounds on the fake gives the listener a fake of its own and moves it
// (rigClock.cold); trailingListeners leaves the routes on the real clock.
//
// The bus client both listeners share (trailingListenersOn) waits for the stream's
// acknowledgement of each stored publish on a clocktest.Fake of its own that nothing moves
// (bus.WithPublishAcknowledgementClock), in place of the wall clock's publishBound, so a stored
// publish on it - either listener's, the delivery's startListenerDelivery runs over the warm one,
// and the publisher's of the Dispatch a rig builds over it - ends when the stream answers or its
// caller's own bound ends, and never because the machine is slow. The agent delivery's wake report
// is what needs it (storeAgentWake): its one attempt is bounded on the delivery configuration's
// still fake (trailingListenersOn), so with this wait it ends by no clock, and an acknowledgement
// the stream sends late is waited for rather than sending the copy back to be reported again
// (TestDispatchQueuesATargetedMessageForASessionNoStoreHolds).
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
// rather than in a log line. It answers the delivery log, for a test that reads its lines, and
// names the durable in d.consumer, as main does, for a test that reads what it acknowledged.
func startListenerDelivery(t *testing.T, d *listenerDeps, configureRelay ...func(*sessionRelays)) *cmdtest.LockedBuffer {
	t.Helper()
	dedupeCache := dedupe.New[bus.MsgKey](10 * time.Minute)
	attemptCache := dedupe.New[bus.MsgKey](5 * time.Minute)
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

// migratedDispatchDatabase is a Dispatch store on an empty database of this test's own carrying
// every migration (Dispatch's storetest.Open), with the person whose writes the tests make
// recorded. It is storetest's rather than internal/testpg's, which starts a container when
// DISPATCH_TEST_DATABASE_URL is unset: testpg links testcontainers-go, whose package init walks
// every process on the machine before any test of this binary runs (internal/testpg/testdb), and
// every leg that runs this package would pay it.
// Without the variable the row skips, as every Postgres-backed Dispatch test does, and storetest's
// skip says what to set; the postgres service that listener_test and its parts start (services,
// BUILD.bazel) sets it.
func migratedDispatchDatabase(t *testing.T) *dispatchstore.Store {
	t.Helper()
	ctx := context.Background()
	database := dispatchstoretest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, rigHuman); err != nil {
		t.Fatalf("record %s as having signed in: %v", rigHuman, err)
	}
	return database
}

// queueingDispatchMux is the real Dispatch API, built the way cmd/dispatch builds it, with the
// listener under test as its ENVOY_URL, queueing a person's targeted message for a session no store
// of the listener's holds through publisher, as cmd/dispatch queues it through its NATS client,
// and calling the listener with the credential configure gives it, where configure is set. A nil
// publisher is the deployment with no NATS, which queues none. Its bounds run on clk
// (DepsInput.Clock), the real clock when clk is nil, as every deployment's do; the relay beside it
// runs on the real clock (relayIntentsBeside).
func queueingDispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, clk clock.Clock, configure func(*dispatchapi.DepsInput),
) http.Handler {
	t.Helper()
	mux, broker, background := dispatchMux(t, database, envoyURL, publisher, clk, configure)
	relayIntentsBeside(t, database, broker, background)
	return mux
}

// dispatchMux is queueingDispatchMux with no relay beside it, answering the API's events broker
// and background too, for a test that runs Dispatch's one outbox itself, publishing events and
// relaying the API's delivery intents, as cmd/dispatch's does with NATS on. Every outbox loop over
// one database takes the same hold, so an outbox started beside the relay would stand by for as
// long as the relay-only loop holds it, and publish nothing.
func dispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, clk clock.Clock, configure func(*dispatchapi.DepsInput),
) (http.Handler, *events.Broker, dispatchapi.Background) {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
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
	input := dispatchapi.DepsInput{
		Store:       database,
		Identity:    caller,
		AgentTokens: tokens,
		ServerURL:   "https://dispatch.example",
		EnvoyURL:    envoyURL,
		Docs:        documents,
		Events:      broker,
		Clock:       clk,
	}
	// Only a client that is there goes in the interface: a nil *bus.Client in it would read as a
	// publisher.
	if publisher != nil {
		input.AgentPublisher = publisher
	}
	if configure != nil {
		configure(&input)
	}
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// The wait returns once the server's lifetime, t.Context(), is cancelled, which it is just
	// before the cleanups run, and it must finish before the database pool closes — the cleanup
	// registered first, so the one registered here runs first. A relay or an outbox a caller starts
	// after this stops first.
	background := dispatchapi.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	return mux, broker, background
}

// relayIntentsBeside runs the outbox's relay of the delivery intents the Dispatch API's writes
// commit beside that API, as cmd/dispatch runs it: no write of Dispatch sends anything itself
// (dispatch://INFRA-7343). It has no publisher, so it publishes no event: it is the relay-only
// loop a deployment with NATS off runs. It stops before the API's wait.
//
// It runs on the real clock whatever the API's: a try it backs off is due when the database's
// clock passes the next_attempt_at the try wrote, which no fake of the rig's moves, so its pause
// is one of production's (retry.Delay). Each try runs the API's own send, whose bounds are the
// API's clock's.
//
// The rig's API has no settle-notice hub (DepsInput.Notices), so a message's create answers the
// attempt its write committed, pending, and a row reads the attempt the relay settles from the
// store (awaitTry).
func relayIntentsBeside(t *testing.T, database *dispatchstore.Store, broker *events.Broker, background dispatchapi.Background) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Broker: broker, Listen: database.Pool.Listener,
			Intents: background.RelayIntent,
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Dispatch's relay of delivery intents to stop", stopped)
	})
}

// relayTry is a post's first attempt as Dispatch's store holds it, with what the relay has
// recorded of its tries on the attempt's delivery intent: how many it backed off, and the last
// one's failure; and whether the attempt holds a live claim, which no older build's sender takes.
type relayTry struct {
	attempt   rigDelivery
	tries     int
	lastError *string
	claimed   bool
}

func (try relayTry) String() string {
	session, failure, last := "", "", ""
	if try.attempt.SessionID != nil {
		session = *try.attempt.SessionID
	}
	if try.attempt.Error != nil {
		failure = *try.attempt.Error
	}
	if try.lastError != nil {
		last = *try.lastError
	}
	return fmt.Sprintf("attempt %s to %q (error %q, claimed %t), %d tries backed off, the last failing %q",
		try.attempt.State, session, failure, try.claimed, try.tries, last)
}

// messageTry and mentionTry read the first attempt of a message, or of a comment's mention of
// target, beside its delivery intent. The claim is judged as an older build's sender judges it
// (model.DeliveryClaimFreeRowSQL).
var (
	messageTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from message_deliveries d
		join delivery_intents i on i.post_kind = 'message' and i.post_id = d.message_id and i.attempt = d.attempt
		where d.message_id = $1 and d.attempt = 1`
	mentionTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from comment_deliveries d
		join delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1`
)

// tried holds of an attempt the relay has tried: settled, or pending with a try backed off.
func tried(try relayTry) bool { return try.attempt.State != "pending" || try.tries > 0 }

// settled holds of an attempt the relay has settled.
func settled(try relayTry) bool { return try.attempt.State != "pending" }

// awaitTry reads the first attempt of the post args name (query, messageTry or mentionTry) from
// the rig's store until done holds of it, moving the rig's clock past each bound a try of the
// relay waits on (step), and answers it as it then stands.
func (rig *dispatchRig) awaitTry(t *testing.T, what, query string, done func(relayTry) bool, args ...any) relayTry {
	t.Helper()
	var try relayTry
	testwait.Until(t, what, func() (string, bool) {
		try = relayTry{}
		if err := rig.database.Pool.QueryRow(t.Context(), query, args...).Scan(
			&try.attempt.SessionID, &try.attempt.State, &try.attempt.Error, &try.tries, &try.lastError, &try.claimed,
		); err != nil {
			t.Fatalf("read the first attempt of %v and its delivery intent: %v", args, err)
		}
		if done(try) {
			return try.String(), true
		}
		return try.String() + "; " + rig.step(), false
	})
	return try
}

// step moves the rig's fake (newDispatchRigOn) to the earliest deadline pending on it, when that
// deadline lies one of rigClockSteps past the fake's present: the bound one of the rig's waits
// armed there and waits out. It reads the deadlines and moves under one hold of the
// fake's lock (clocktest.Fake.SetWhen), so nothing is armed between the reading and the move, and
// it moves past no deadline it did not read: a deadline another span off, a listener call's window
// among them, holds the fake where it stands until whatever armed it stops it. It answers what it
// read, for the wait that calls it to name; a rig on the real clock moves nothing.
func (rig *dispatchRig) step() string {
	if rig.clock == nil {
		return "the rig runs on the real clock"
	}
	armed, moved := rig.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		return armed[0], slices.Contains(rigClockSteps, armed[0].Sub(now))
	})
	return fmt.Sprintf("the rig's clock armed %v, moved %t, now at %s", armed, moved, rig.clock.Now())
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
	frame := testwait.Receive(t, "a frame to reach "+s.id+"'s own consumer", s.standIn.frames)
	return string(frame.msg.Data)
}

// stored is every message the stream holds on subject, in stream order, read through the warm
// listener's client.
func (rig *dispatchRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	stored, err := readStored(testwait.Context(t), rig.warm.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return stored
}

// storedWith is how many of the messages the stream holds on subject carry text.
func (rig *dispatchRig) storedWith(t *testing.T, subject, text string) int {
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
func (rig *dispatchRig) nothingStoredFor(t *testing.T, s *rigSession) {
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
func (rig *dispatchRig) nothingRelayedTo(t *testing.T, s *rigSession) {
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
func (rig *dispatchRig) relayedBeforeMarker(t *testing.T, s *rigSession, prefix string) []relayedFrame {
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
func (rig *dispatchRig) storeMarker(t *testing.T, s *rigSession, prefix string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	marker := listenerTestEnvelope(subject, prefix+id.New())
	if _, err := rig.warm.client.JS().Publish(subject, marshalListenerEnvelope(t, marker), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker
}

// asHuman makes one Dispatch request as the person who signed in: a comment and a broadcast carry
// a human's identity.
func (rig *dispatchRig) asHuman(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, rigUserHeader, rigHuman)
}

// asHumanMovingClock is asHuman for a request whose answer waits out bounds or pauses armed on the
// rig's fake: the request runs on a goroutine of its own (serveOnItsOwn), under t's context so one
// a failed test left waiting returns, and the rig's clock is moved past each of them (step) until
// Dispatch answers. On a rig with no fake it is asHuman.
func (rig *dispatchRig) asHumanMovingClock(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	if rig.clock == nil {
		return rig.asHuman(t, method, target, body)
	}
	answered := serveOnItsOwn(rig.dispatch, dispatchRequest(t, method, target, body, rigUserHeader, rigHuman).WithContext(t.Context()))
	var recorder *httptest.ResponseRecorder
	testwait.Until(t, fmt.Sprintf("Dispatch's answer to %s %s, the rig's clock moved past each bound and pause it waits out", method, target),
		func() (string, bool) {
			select {
			case recorder = <-answered:
				return "Dispatch answered", true
			default:
			}
			return rig.step(), false
		})
	return recorder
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
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, dispatchRequest(t, method, target, body, header, value))
	return recorder
}

// dispatchRequest is one Dispatch request carrying body as JSON, none when body is nil, and header.
func dispatchRequest(t *testing.T, method, target string, body any, header, value string) *http.Request {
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
	return request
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
	testwait.Until(t, "every recipient of broadcast "+broadcastID+" to have a settled attempt", func() (string, bool) {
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
		return fmt.Sprintf("recipients %#v", stored.Recipients), settled
	})
}

type rigFailure struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// mention posts one comment mentioning sessionID and returns its mention's first attempt once
// done holds of it (awaitTry: tried or settled). The create answers the attempt pending: the relay
// beside the rig's Dispatch sends it after the commit and settles it, or backs it off
// (relayIntentsBeside). On a rig with a fake, the create and the relay's try wait out what they arm
// on it, and the rig's clock is moved past each (asHumanMovingClock, step).
func (rig *dispatchRig) mention(t *testing.T, issueKey, sessionID, body string, done func(relayTry) bool) relayTry {
	t.Helper()
	created := rig.asHumanMovingClock(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body":     body,
		"delivery": rigDeliveryMode,
		"mentions": []map[string]any{{"target": "session:" + sessionID}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("comment mentioning %s: status=%d body=%s",
			sessionID, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	return rig.awaitTry(t, "the relay's try of the mention of "+sessionID, mentionTry, done, comment.ID, "session:"+sessionID)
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

	attempt := rig.mention(t, key, planner.id, "Please take this one.", settled).attempt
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
//
// Dispatch and the cold listener run on one fake clock, as on one machine's: each read of the
// stalled bucket ends at the listener's own bound (roleHolderReadTimeout) once the rig's clock
// passes it, moved past only once armed at the moment its span names (step). The mention's relay
// backs its attempt off on that answer, the listener's outage (dispatch://INFRA-7343: a transport
// failure is tried again for a day), so its attempt stays pending, its try's cause recorded on its
// delivery intent. Once the
// broadcast is refused, the stream holds nothing on either session's agent subject
// (nothingStoredFor), and nothing reaches either session's stand-in before a marker stored after
// the answer (nothingRelayedTo), which the listener relays behind any copy on any subject the
// session's consumer follows.
func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newDispatchRigOn(t, rigClock{fake: clocktest.New(time.Now()), cold: true})
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")
	key := rig.issueKey(t, "A mention while the bucket cannot be read")
	stallSessionReads(t, rig.cold.consumers, rig.cold.sessions)

	response := rig.asHumanMovingClock(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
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
	rig.nothingStoredFor(t, planner)
	rig.nothingStoredFor(t, tester)
	rig.nothingRelayedTo(t, planner)
	rig.nothingRelayedTo(t, tester)

	try := rig.mention(t, key, planner.id, "Please take this one.", tried)
	if try.attempt.State != "pending" || try.attempt.Error != nil || try.tries < 1 || try.lastError == nil {
		t.Fatalf("the mention's first try: %s; want its attempt pending, no error on it, and the try backed off with a recorded cause", try)
	}
	// "no live session <id>" (contracts.NoLiveSession, then the id) and anything starting with it
	// alike: that prefix is the contract the relay retries a gone session on within its take-over
	// window and then settles the attempt with, and the dashboard prints verbatim.
	if strings.HasPrefix(*try.lastError, contracts.NoLiveSession+" ") {
		t.Fatalf("the mention's try recorded %q, which Dispatch and the dashboard read as a session that has ended",
			*try.lastError)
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

// agentWakesStored is every agent wake report for sessionID the stream holds on
// bus.LegionWakeTopic, in the order it stored them, each with the moment the stream stored it.
func (rig *dispatchRig) agentWakesStored(t *testing.T, sessionID string) []bus.StoredMessage {
	t.Helper()
	var reports []bus.StoredMessage
	for _, message := range rig.stored(t, bus.LegionWakeTopic) {
		if wakeNamed(wakeReportIn(t, &natsgo.Msg{Data: message.Data}), wakeKindAgent, sessionID) {
			reports = append(reports, message)
		}
	}
	return reports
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
//
// The create answers the attempt pending: the relay beside Dispatch (relayIntentsBeside) asks the
// listener, hears "no live session" and queues the message, and the row reads the attempt it
// settled (awaitTry). The relay's retries through a listener take-over are its own, proven in
// internal/dispatch/api; this rig's window is rigTakeoverWindow, so the first answer queues. The
// agent wait is the NATS server's (NakWithDelay), which no clock of this process drives: it is
// judged by the stream's own record of when it stored the copy and the wake.
func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newDispatchRigOn(t, rigClock{fake: clocktest.New(time.Now())})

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

		response := rig.asHumanMovingClock(t, http.MethodPost, "/api/v1/agents/"+tc.session+"/messages", map[string]any{
			"body": "Pick the release back up.", "delivery": rigDeliveryMode,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("message %s: status=%d body=%s", tc.session, response.Code, response.Body.String())
		}
		message := decodeRigBody[struct {
			ID string `json:"id"`
		}](t, response)
		attempt := rig.awaitTry(t, "the relay to settle the message to "+tc.session, messageTry, settled, message.ID)
		if got := attempt.attempt; got.State != "queued" || got.Error != nil || got.SessionID == nil || *got.SessionID != tc.session {
			t.Fatalf("the message's attempt: %s; want it queued for %s with no failure", attempt, tc.session)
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

		testwait.Eventually(t, "the listener to report the wake of "+tc.session, func() bool {
			return len(recordsFor(deliveryRecords(t, rig.deliveryLog.String(), "listener agent wake reported"), tc.session)) > 0
		})
		// The listener acknowledges the copy once the stream has stored its wake: the stream then
		// delivers it to the durable no more, so nothing decides it again, and the delivery lines
		// and the wake reports read below are all there will be of it.
		ctx := testwait.Context(t)
		testwait.Until(t, "the listener's durable to acknowledge the copy queued for "+tc.session, func() (string, bool) {
			info, err := rig.warm.client.JS().ConsumerInfo(bus.Stream, rig.warm.consumer, natsgo.Context(ctx))
			if err != nil {
				return "consumer info: " + err.Error(), false
			}
			return fmt.Sprintf("ack floor %d, the copy at %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
		logs := rig.deliveryLog.String()
		if reports := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), tc.session); len(reports) != 1 ||
			reports[0].Level != "INFO" || reports[0].EventID != queued.EventID || reports[0].Topic != subject {
			t.Fatalf("want one INFO wake line for the queued copy %s on %s, got %#v:\n%s", queued.EventID, subject, reports, logs)
		}
		requireEventLines(t, "the listener's delivery log", logs, queued.EventID, aloneEventLines...)
		// One report is the count however late the stream acknowledges it: the delivery's one
		// attempt (storeAgentWake) is bounded on its configuration's still fake (trailingListenersOn)
		// and the bus's wait for the acknowledgement on the client's own still fake
		// (stillRouteListeners), so the two end by no clock, and a late acknowledgement is waited for
		// and stores one report. A bound on the wall clock would end the attempt although the stream
		// stored the report, send the copy back, and store a second report at its next delivery.
		wakes := rig.agentWakesStored(t, tc.session)
		if len(wakes) != 1 {
			t.Fatalf("%d agent wake reports for %s, want one:\n%s", len(wakes), tc.session, logs)
		}
		if waited := wakes[0].Time.Sub(stored.Time); waited < dispatchRigAgentWait {
			t.Errorf("the wake of %s was stored %s after the copy was, want at least the agent wait of %s: the copy waits once first",
				tc.session, waited, dispatchRigAgentWait)
		}

		returned := rig.registerSession(t, tc.session, "Released planner")
		var handed contracts.Envelope
		if frame := returned.awaitFrame(t); json.Unmarshal([]byte(frame), &handed) != nil || handed.EventID != queued.EventID {
			t.Fatalf("the session %s that came back was handed %q, want the queued copy %s", tc.session, frame, queued.EventID)
		}
	}
}
