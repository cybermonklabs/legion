// A session's interest record can be larger than one NATS message. POST /v1/interests/subscribe
// still registers such a session, reads its record back whole and renews the claims of its
// process at every heartbeat. A write the bus still refuses for its size is the caller's own input,
// answered 413 with the size and the bound, never the bus-unavailable 503 a retry cannot clear.
// Every case drives the real route over the package's own NATS server.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// These counts put the long cases just above 64 KiB, while leaving the short
// controls comfortably below even the chunk writer's reserved header space.
const (
	recordTestMaxPayload = 64 << 10
	recordTestTopicCount = 24
	recordTestLongToken  = 3000
	recordTestShortToken = 10
)

func recordSizeBus(t *testing.T, maxValue int32) (*bus.Client, string) {
	t.Helper()
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", recordTestMaxPayload), []string{"-js"}, true)
	testnats.Provisioned(t, url, preCutStore()...)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect to the small-payload server: %v", err)
	}
	t.Cleanup(client.Close)
	if got := client.Conn.MaxPayload(); got != recordTestMaxPayload {
		t.Fatalf("server max payload = %d, want %d", got, recordTestMaxPayload)
	}
	if maxValue != 0 {
		// The provisioning made the interest bucket with no bound on a value; the operator's
		// update of the bucket's stream gives it maxValue (testnats.UpdateStream).
		js, err := client.Conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		info, err := js.StreamInfo("KV_" + bus.InterestBucket)
		if err != nil {
			t.Fatalf("read the interest bucket's stream: %v", err)
		}
		bounded := info.Config
		bounded.MaxMsgSize = maxValue
		testnats.UpdateStream(t, js, bounded)
	}
	return client, url
}

// openRouteTestRegistries opens real interest and session registries, with stores and
// sessionOptions on their opens, and waits for their caches. The record size and body limit tests
// use them to serve requests. The sender stamp, socket read error, and publish refusal tests use
// them to set up cache hits and misses.
func openRouteTestRegistries(t *testing.T, client *bus.Client, stores []store.OpenOption, sessionOptions ...session.SessionRegistryOption) (*store.Registry, *session.SessionRegistry) {
	t.Helper()
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, stores...)
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the interest and role claim caches: %v", err)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, sessionOptions...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn)
=======
	sessions, err := openSessionRegistry(t, ctx, client.Conn)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	return registry, sessions
}

func recordSizeRegistration(t *testing.T, maxValue int32) (*listenerDeps, *clocktest.Fake) {
	t.Helper()
	client, url := recordSizeBus(t, maxValue)
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	// Both registries run on the fake, as a listener runs both on the wall clock: a renewal is
	// stamped with the registration time the session registry stamps.
	registry, sessions := openRouteTestRegistries(t, client, []store.OpenOption{store.WithClock(fake.Now)}, session.WithSessionClock(fake.Now))
	// Match the claim renewal rig's consumer and kept-role drain setup, on the
	// server with the lower payload limit.
	consumers, err := connectSessionDelivery([]string{url}, bus.SessionConsumerInactiveThreshold, nil, logging.NewWithWriter("test", io.Discard))
	if err != nil {
		t.Fatalf("open the session-consumer connection: %v", err)
	}
	t.Cleanup(consumers.close)
	consumers.relay = &recordingRelay{}
	consumers.clock = fake
	deps := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: consumers, clock: fake})
	return deps, fake
}

func requireRecordPayloadSide(t *testing.T, client *bus.Client, topics []string, pastMax bool) {
	t.Helper()
	if size, maxPayload := len(mustJSON(t, topics)), int(client.Conn.MaxPayload()); (size > maxPayload) != pastMax {
		t.Fatalf("the topics take %d bytes as JSON against the server's max payload of %d bytes: the case wants past it %v", size, maxPayload, pastMax)
	}
}

// wideTopics is a registration's topics of the shape a session with many issues sends: one
// wildcard over a project's issues, count issue topics under it whose last token holds
// tokenBytes letters, and the lane of role. Every issue topic is inside the wildcard, so the
// session consumer's filter reduces to a few subjects whatever their length, and only the
// interest record grows with them.
func wideTopics(count, tokenBytes int, role string) []string {
	topics := make([]string, 0, count+2)
	topics = append(topics, "notifications.dispatch.issue.K-0.>")
	for i := range count {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.K-0.t%04d-%s", i, strings.Repeat("x", tokenBytes)))
	}
	return append(topics, contracts.RoleTopicPrefix+role)
}

// registerTopics sends one registration of topics for sessionID by holdingProcess through
// subscribe, asking for the session's own consumer, and returns the answer.
func registerTopics(t *testing.T, subscribe http.Handler, sessionID string, topics []string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id":         sessionID,
		"topics":             topics,
		"delivery":           map[string]any{"consumer": true, "epoch": "e"},
		"client_instance_id": holdingProcess,
	})
	if err != nil {
		t.Fatalf("encode the registration: %v", err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(body))
	testwait.Returns(t, "the registration of "+sessionID+" to answer", func() {
		subscribe.ServeHTTP(recorder, request)
	})
	t.Logf("registration of %s: %d topics, %d request bytes: answered %d (Retry-After %q) %.400s",
		sessionID, len(topics), len(body), recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.Bytes())
	return recorder
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}

// requireWideRegistrationRenews registers sessionID's wide topics twice, the first registration
// and the heartbeat after it, and requires each to be answered 200, to renew the claim the
// session's process holds, and to leave a record that reads back whole from the bucket. pastMax
// says which side of the server's max payload the topics' JSON must be on, so the case and its
// control cannot drift to the same side.
func requireWideRegistrationRenews(t *testing.T, sessionID string, tokenBytes int, pastMax bool) {
	t.Helper()
	const role = "legion-controller"
	topics := wideTopics(recordTestTopicCount, tokenBytes, role)
	deps, fake := recordSizeRegistration(t, 0)
	requireRecordPayloadSide(t, deps.client, topics, pastMax)
	subscribe := subscribeHandler(deps, "test-machine", logging.New("test"))

	lapsed := fake.Now().Add(-time.Hour).UnixMilli()
	claim := store.RoleClaim{
		HolderSessionID: sessionID, ClaimedAt: lapsed, RenewedAt: lapsed, PreviousSessionID: "ses_renewal_predecessor",
	}
	if _, err := registryRoleKV(t, deps.registry).Put(role, mustJSON(t, claim)); err != nil {
		t.Fatalf("seed %s's unrenewed claim: %v", role, err)
	}
	ctx := testwait.Context(t)
	if _, err := deps.registry.UpsertWithin(ctx, store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{contracts.RoleTopicPrefix + role}, nil); err != nil {
		t.Fatalf("register %s's interest in %s's lane: %v", sessionID, role, err)
	}
	testwait.Until(t, role+" to reach the role claim view", func() ([]string, bool) {
		held, err := deps.registry.RolesHeldBy(sessionID)
		return held, err == nil && slices.Contains(held, role)
	})

	for _, heartbeat := range []string{"the first registration", "the heartbeat after it"} {
		fake.Advance(time.Second)
		registered := fake.Now().UnixMilli()
		recorder := registerTopics(t, subscribe, sessionID, topics)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s was answered %d, want 200: %.400s", heartbeat, recorder.Code, recorder.Body.Bytes())
		}
		var answer listenerwire.SubscribeResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer to %s: %v", heartbeat, err)
		}
		claim, err := deps.registry.RoleClaim(ctx, role)
		if err != nil {
			t.Fatalf("read %s's claim after %s: %v", role, heartbeat, err)
		}
		if claim.ClientInstanceID != holdingProcess || claim.RenewedAt != registered {
			t.Fatalf("after %s the claim is %+v, want it adopted by %q and renewed at %d", heartbeat, claim, holdingProcess, registered)
		}
		row, _, err := deps.registry.RefreshAt(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s's record from the bucket after %s: %v", sessionID, heartbeat, err)
		}
		if !slices.Equal(row.Topics, answer.Interest.Topics) {
			t.Fatalf("after %s the bucket's record holds %d topics, want the %d the answer named", heartbeat, len(row.Topics), len(answer.Interest.Topics))
		}
		for _, topic := range topics {
			if !slices.Contains(row.Topics, topic) {
				t.Fatalf("after %s the bucket's record lacks %s, one of the %d topics registered", heartbeat, topic, len(topics))
			}
		}
		t.Logf("%s: the record reads back whole, %d topics; the claim was renewed at %d", heartbeat, len(row.Topics), claim.RenewedAt)
	}
}

// The case: the topics exceed the test server's max payload.
func TestARegistrationPastTheMaxPayloadIsStoredWholeAndRenewsItsClaim(t *testing.T) {
	t.Parallel()
	requireWideRegistrationRenews(t, "ses_wide_long_topics", recordTestLongToken, true)
}

// The control: the same number of shorter topics fits within one message.
func TestARegistrationUnderTheMaxPayloadIsStoredWholeAndRenewsItsClaim(t *testing.T) {
	t.Parallel()
	requireWideRegistrationRenews(t, "ses_wide_short_topics", recordTestShortToken, false)
}

// An interest bucket whose largest value is smaller than a record refuses that record's write
// however often it is sent, so the registration is answered 413 naming the record's size and the
// bucket's bound, with no Retry-After, and the client is not told to retry a write that cannot
// land. A registration whose record fits the same bucket is the control: it is answered 200.
func TestARegistrationTheBusRefusesForItsSizeIsAnsweredTooLarge(t *testing.T) {
	t.Parallel()
	const valueBound = 4096
	deps, _ := recordSizeRegistration(t, valueBound)
	subscribe := subscribeHandler(deps, "test-machine", logging.New("test"))

	if control := registerTopics(t, subscribe, "ses_record_fits", []string{"notifications.team.heartbeat"}); control.Code != http.StatusOK {
		t.Fatalf("a registration whose record fits the bucket was answered %d, want 200", control.Code)
	}
	recorder := registerTopics(t, subscribe, "ses_record_too_large", wideTopics(100, 40, "legion-controller"))
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a registration whose record is larger than the bucket's largest value was answered %d, want 413", recorder.Code)
	}
	if retry := recorder.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("the 413 carries Retry-After %q, want none: the same write is refused at every retry", retry)
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal: %v", err)
	}
	if !strings.Contains(refusal.Error, bus.ErrTooLarge.Error()) || !strings.Contains(refusal.Error, fmt.Sprint(valueBound)) || strings.Contains(refusal.Error, busUnansweredPrefix) {
		t.Fatalf("the refusal says %q, want it to name %q and the bound of %d bytes, and not %q", refusal.Error, bus.ErrTooLarge, valueBound, busUnansweredPrefix)
	}
}

// A registration whose topics no wildcard among them covers keeps every topic in its session
// consumer's filter, and a filter past the server's max payload makes a consumer create request
// the bus refuses however often it is sent. So the registration is answered 413 naming the filter's
// size and the bound, with no Retry-After, rather than a 503 the client retries for good. The
// control is the same topics under a wildcard that covers them, whose filter reduces to a few
// subjects: it is answered 200, and its record, larger than one message, is stored in chunks.
func TestARegistrationWhoseConsumerFilterIsPastTheMaxPayloadIsAnsweredTooLarge(t *testing.T) {
	t.Parallel()
	deps, _ := recordSizeRegistration(t, 0)
	budgetsUntilTheDeadline(t, deps)
	subscribe := subscribeHandler(deps, "test-machine", logging.New("test"))
	covered := wideTopics(recordTestTopicCount, recordTestLongToken, "legion-controller")
	requireRecordPayloadSide(t, deps.client, covered, true)
	if control := registerTopics(t, subscribe, "ses_filter_reduces", covered); control.Code != http.StatusOK {
		t.Fatalf("the topics under a wildcard that covers them were answered %d, want 200", control.Code)
	}
	recorder := registerTopics(t, subscribe, "ses_filter_too_large", covered[1:])
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("the topics no wildcard covers were answered %d, want 413", recorder.Code)
	}
	if retry := recorder.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("the 413 carries Retry-After %q, want none: the same create is refused at every retry", retry)
	}
	var refusal listenerwire.DeliveryRefusal
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal: %v", err)
	}
	maxPayload := deps.client.Conn.MaxPayload()
	if !strings.Contains(refusal.Error, "max payload") || !strings.Contains(refusal.Error, fmt.Sprint(maxPayload)) {
		t.Fatalf("the refusal says %q, want it to name the server's max payload of %d bytes", refusal.Error, maxPayload)
	}
	t.Logf("the refusal: %+v", refusal)
}

// requireStoppedSessionKnown registers sessionID's wide topics of tokenBytes letters each, and a
// team topic beside them, stops it cleanly and removes its interest row so the known-session
// record is the one store left that knows it. It then sends to the session and publishes on the
// team topic, and requires the send to be stored for it (200, stopped) rather than refused 404,
// the publish to count it as a recipient that is not connected, and the record to hold every
// topic registered. The publish is on a team topic because
// the publish route refuses a `notifications.dispatch.` topic, which Dispatch alone publishes. Every
// one of the three is read and logged before any is judged, so a run that fails names all three
// answers.
//
// The routes run on a fake clock the case never moves (stillClock), so no bound the registration
// arms on it can end: its budget (sendRequestBudget, 3.5 s), its consumer calls' and its
// known-session record write's (knownRecordWriteTimeout, 1 s). The record is the registration's
// last write, and one its bound no longer covers is answered 503 with no record at all. With only
// the budget and the consumer calls given the time left before the test binary's deadline
// (budgetsUntilTheDeadline), the write would keep its 1 s of the real clock, and a record past the
// server's max payload, written in chunks, can run past it on a loaded machine. So the case
// asserts what the registration writes, not how soon, and the send waits through the shared wait
// (sendOnStillClock), which names a route that never answers. The rows that assert those bounds
// move their clock past them (registration_known_record_test.go) or keep them
// (write_routes_frozen_bus_test.go).
func requireStoppedSessionKnown(t *testing.T, sessionID string, tokenBytes int, pastMax bool) {
	t.Helper()
	const topic = "notifications.team.counted"
	client, url := recordSizeBus(t, 0)
	rig := newRecipientRigOn(t, client, url)
	rig.stillClock()
	topics := wideTopics(recordTestTopicCount, tokenBytes, "legion-controller")
	topics = append(topics[:len(topics)-1], topic) // no role lane: the session holds no role
	requireRecordPayloadSide(t, client, topics, pastMax)
	rig.register(t, recipientSender, []string{topic})
	rig.knownSessionRig.register(t, sessionID, map[string]any{"topics": topics})
	rig.stop(t, sessionID)
	rig.removeInterest(t, sessionID)

	sent := rig.sendOnStillClock(t, sessionID, nil)
	t.Logf("a send to the stopped %s: status %d, state %q, recipient_state %q, error %q", sessionID, sent.status, sent.State, sent.RecipientState, sent.Error)
	published := rig.publish(t, topic, "stopped-"+sessionID)
	t.Logf("a publish on %s: %s", topic, strings.TrimSpace(published.Body.String()))
	record, known := rig.known.Get(sessionID)
	t.Logf("%s's known-session record: known %v, %d topics, %d bytes of them as JSON", sessionID, known, len(record.Topics), len(mustJSON(t, record.Topics)))

	sent.requireAnswer(t, "a send to the stopped "+sessionID, sessionStateStopped, session.Gone)
	assertCounts(t, published, 1, 0)
	if !known {
		t.Fatalf("the known-session store holds no record of %s", sessionID)
	}
	for _, registered := range topics {
		if !slices.Contains(record.Topics, registered) {
			t.Fatalf("%s's known-session record lacks %s, one of the %d topics registered", sessionID, registered, len(topics))
		}
	}
}

// The case: the topics exceed the test server's max payload. The known-session
// record is stored in chunks, so once the session stops a send is stored for it
// and a publish on its topics counts it.
func TestAStoppedSessionPastTheMaxPayloadIsStillSentToAndCounted(t *testing.T) {
	t.Parallel()
	requireStoppedSessionKnown(t, "ses_known_wide_long", recordTestLongToken, true)
}

// The control: the same number of shorter topics fits within one message.
func TestAStoppedSessionUnderTheMaxPayloadIsSentToAndCounted(t *testing.T) {
	t.Parallel()
	requireStoppedSessionKnown(t, "ses_known_wide_short", recordTestShortToken, false)
}
