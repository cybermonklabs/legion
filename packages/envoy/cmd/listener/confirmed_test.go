package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func publishTo(t *testing.T, client *bus.Client, subject string, item contracts.Envelope) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := client.PublishCoreContext(ctx, subject, item); err != nil {
		t.Fatalf("publish %s to %s: %v", item.Topic, subject, err)
	}
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the publish to %s: %v", subject, err)
	}
}

func (h listenerDeliveryHarness) publishDeps(t *testing.T) *listenerDeps {
	t.Helper()
	return holdRouteBounds(&listenerDeps{
		client:    h.client,
		registry:  h.registry,
		sessions:  h.sessions,
		delivery:  &h.config,
		confirmed: newConfirmedRecord(t),
	})
}

func newConfirmedRecord(t *testing.T) *dedupe.Cache {
	t.Helper()
	confirmed := dedupe.New(10 * time.Minute)
	t.Cleanup(confirmed.Stop)
	return confirmed
}

func withRoleClaimDrain(t *testing.T, d *listenerDeps) *listenerDeps {
	t.Helper()
	cache := dedupe.New(10 * time.Minute)
	t.Cleanup(cache.Stop)
	attempts := dedupe.New(5 * time.Minute)
	t.Cleanup(attempts.Stop)
	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("publish route log:\n%s", logs.String())
		}
	})
	d.delivery = &listenerDeliveryHandlerConfig{
		client:              d.client,
		forwardRole:         startRoleForward(d.client, clock.Real()),
		registry:            d.registry,
		sessions:            d.sessions,
		dedupeCache:         cache,
		attemptCache:        attempts,
		logger:              logging.NewWithWriter("test", logs),
		messagesDelivered:   metrics.New().NewCounter("test_messages_delivered", "test"),
		roleKeptExpired:     metrics.New().NewCounter("test_role_kept_expired", "test"),
		roleDeadLetters:     metrics.New().NewCounter("test_role_dead_letters", "test"),
		roleReceipts:        metrics.New().NewCounter("test_role_receipts", "test"),
		roleKeptUndecodable: metrics.New().NewCounter("test_role_kept_undecodable", "test"),
		publishDeadLetter:   d.client.PublishStoredAs,
		publishExpiryNotice: d.client.PublishKeptCopyExpiry,
		keepPublish:         d.client.PublishStoredAckKeptFor,
		roleKeepDrains:      newRoleKeepGuards(),
		followedWakes:       &followedWakeMemo{},
		now:                 time.Now,
		consumerGrant: answeredBy(func(ctx context.Context) (bool, error) {
			err := d.client.ProbeConsumerCalls(ctx)
			return err == nil, err
		}),
	}
	return d
}

func withPublishRoute(t *testing.T, d *listenerDeps) *listenerDeps {
	t.Helper()
	withRoleClaimDrain(t, d)
	d.confirmed = newConfirmedRecord(t)
	return d
}

func startStandIn(t *testing.T, uri, sessionID string) <-chan contracts.Envelope {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	frames := make(chan contracts.Envelope, 16)
	released := make(chan struct{})
	var (
		mu          sync.Mutex
		ended       bool
		running     sync.WaitGroup
		undecodable []error
	)
	subscription, err := conn.Subscribe(contracts.LegacyAgentSubject(sessionID), func(message *natsgo.Msg) {
		mu.Lock()
		if ended {
			mu.Unlock()
			return
		}
		running.Add(1)
		mu.Unlock()
		defer running.Done()
		var frame contracts.Envelope
		if err := json.Unmarshal(message.Data, &frame); err != nil {
			mu.Lock()
			undecodable = append(undecodable, err)
			mu.Unlock()
			return
		}
		select {
		case frames <- frame:
		case <-released:
		}
	})
	if err != nil {
		t.Fatalf("stand-in %s subscribe: %v", sessionID, err)
	}
	t.Cleanup(func() {
		_ = subscription.Unsubscribe()
		close(released)
		mu.Lock()
		ended = true
		mu.Unlock()
		testwait.Returns(t, fmt.Sprintf("the callbacks of the stand-in %s to return once their hand-over was released", sessionID), running.Wait)
		mu.Lock()
		defer mu.Unlock()
		for _, err := range undecodable {
			t.Errorf("stand-in %s decode frame: %v", sessionID, err)
		}
	})
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("stand-in %s flush: %v", sessionID, err)
	}
	return frames
}

func claimRoleFor(t *testing.T, registry *store.Registry, sessions *session.SessionRegistry, sessionID, role string, capabilities []string) {
	t.Helper()
	if _, _, err := sessions.PutWithin(testwait.Context(t), sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: capabilities}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	if _, err := registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: sessionID, MachineID: "test-machine", Role: role}); err != nil {
		t.Fatalf("claim %s for %s: %v", role, sessionID, err)
	}
}

func publishThrough(d *listenerDeps, body string) (*httptest.ResponseRecorder, time.Duration) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	started := time.Now()
	publishHandler(d, logging.New("test")).ServeHTTP(recorder, request)
	return recorder, time.Since(started)
}

func expectFrames(t *testing.T, frames <-chan contracts.Envelope, want int) []contracts.Envelope {
	t.Helper()
	got := make([]contracts.Envelope, 0, want)
	for len(got) < want {
		got = append(got, testwait.Receive(t, fmt.Sprintf("frame %d of the %d the stand-in is sent, after %d", len(got)+1, want, len(got)), frames))
	}
	select {
	case frame := <-frames:
		t.Fatalf("the stand-in received frame %d (event %s, dedupe key %s), want %d", want+1, frame.EventID, frame.DedupeKey, want)
	default:
	}
	return got
}

func noFurtherFrame(t *testing.T, publisher *natsgo.Conn, sessionID string, frames <-chan contracts.Envelope) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	marker := listenerTestEnvelope(subject, "frame-marker-"+id.New())
	if err := publisher.Publish(subject, marshalListenerEnvelope(t, marker)); err != nil {
		t.Fatalf("publish the marker frame to %s: %v", subject, err)
	}
	frame := testwait.Receive(t, fmt.Sprintf("the marker frame published to %s after every forward of the code under test", sessionID), frames)
	if frame.EventID != marker.EventID {
		t.Fatalf("the stand-in %s received frame event %s (dedupe key %s, topic %s) before the marker published after every forward, want nothing past the frames it was sent",
			sessionID, frame.EventID, frame.DedupeKey, frame.Topic)
	}
}

func nothingHeardBefore(t *testing.T, sub *natsgo.Subscription, what string) {
	t.Helper()
	token := "marker " + id.New()
	marker := &natsgo.Msg{Sub: sub, Reply: markerSubject(sub.Subject)}
	if err := marker.Respond([]byte(token)); err != nil {
		t.Fatalf("publish the marker to %s: %v", marker.Reply, err)
	}
	heard, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("the marker published to %s after the code under test returned did not reach the probe of %s: %v", marker.Reply, sub.Subject, err)
	}
	if heard.Subject != marker.Reply || string(heard.Data) != token {
		t.Fatalf("%s was published: the probe of %s was handed %s on %s before the marker published after the code under test returned",
			what, sub.Subject, heard.Data, heard.Subject)
	}
}

func markerSubject(subscribed string) string {
	tokens := strings.Split(subscribed, ".")
	for i, token := range tokens {
		if token == "*" || token == ">" {
			tokens[i] = "test-marker"
		}
	}
	return strings.Join(tokens, ".")
}

func noException(t *testing.T, probe *natsgo.Subscription) {
	t.Helper()
	nothingHeardBefore(t, probe, "a delivery exception")
}

func returnedFor(handler natsgo.MsgHandler, eventID string) (natsgo.MsgHandler, <-chan struct{}) {
	returned := make(chan struct{})
	var once sync.Once
	return func(msg *natsgo.Msg) {
		handler(msg)
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil && item.EventID == eventID {
			once.Do(func() { close(returned) })
		}
	}, returned
}

func exceptionProbe(t *testing.T, client *bus.Client) *natsgo.Subscription {
	t.Helper()
	probe, err := client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe to the exception lanes: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the exception probe: %v", err)
	}
	return probe
}

// A live holder answers no receipt, so its forward counts as delivered once the stream stored it:
// the sender is answered 200 after the one forward, and the holder is not sent the envelope again.
func TestPublishRouteAnswersStoredOnceTheHoldersForwardIsKept(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const role = "stored-forward"
	claimRoleFor(t, harness.registry, harness.sessions, "ses_holder", role, nil)
	frames := startStandIn(t, testnats.URL(t), "ses_holder")
	probe := exceptionProbe(t, harness.client)

	recorder, elapsed := publishThrough(harness.publishDeps(t), `{"topic":"`+contracts.RoleTopicPrefix+role+`","message":"take this","idempotency_key":"stored-1"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d after %s, want 200; body %s", recorder.Code, elapsed, recorder.Body.String())
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if answer.Holder != "ses_holder" || answer.DedupeKey != "publish.stored-1" {
		t.Fatalf("answer %s, want holder ses_holder and dedupe key publish.stored-1", recorder.Body.String())
	}
	for i, frame := range expectFrames(t, frames, 1) {
		if frame.EventID != answer.EventID || frame.DedupeKey != roleForwardDedupePrefix+"publish.stored-1" || frame.Topic != contracts.RoleTopicPrefix+role {
			t.Fatalf("frame %d: event %s dedupe key %s topic %s, want the answered event %s under %s on its role topic", i+1, frame.EventID, frame.DedupeKey, frame.Topic, answer.EventID, roleForwardDedupePrefix+"publish.stored-1")
		}
	}
	noFurtherFrame(t, harness.client.Conn, "ses_holder", frames)
	noException(t, probe)
}

// A holder whose session holds no NATS connection - its process is down, or it reads its messages
// from its own JetStream consumer - is answered 200 all the same: the stream holds the forward on
// the holder's agent subject, where the holder's consumer delivers it with acknowledgement and
// redelivery. Nothing answers a receipt there, and the send waits for none.
func TestPublishRouteStoresTheForwardForAHolderThatIsNotConnected(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const role = "offline-holder"
	claimRoleFor(t, harness.registry, harness.sessions, "ses_offline", role, nil)
	probe := exceptionProbe(t, harness.client)

	recorder, elapsed := publishThrough(harness.publishDeps(t), `{"topic":"`+contracts.RoleTopicPrefix+role+`","message":"while nobody listens","idempotency_key":"offline-1"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d after %s, want 200; body %s", recorder.Code, elapsed, recorder.Body.String())
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if answer.Holder != "ses_offline" || answer.DedupeKey != "publish.offline-1" {
		t.Fatalf("answer %s, want holder ses_offline and dedupe key publish.offline-1", recorder.Body.String())
	}
	subject := contracts.LegacyAgentSubject("ses_offline")
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, subject, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream's forward on %s: %v", subject, err)
	}
	var forwarded contracts.Envelope
	if err := json.Unmarshal(stored.Data, &forwarded); err != nil {
		t.Fatalf("decode the stored forward %s: %v", stored.Data, err)
	}
	if forwarded.EventID != answer.EventID || forwarded.DedupeKey != roleForwardDedupePrefix+"publish.offline-1" || forwarded.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the stream holds event %s dedupe key %s topic %s on %s, want the answered event %s under %s on its role topic",
			forwarded.EventID, forwarded.DedupeKey, forwarded.Topic, subject, answer.EventID, roleForwardDedupePrefix+"publish.offline-1")
	}
	if count := storedForwards(t, harness.client, subject); count != 1 {
		t.Fatalf("the stream holds %d messages on %s, want the one forward", count, subject)
	}
	noException(t, probe)
}

// The publish route names its role forward with the forward's own Nats-Msg-Id (bus.ForwardMsgID
// of the forward's dedupe key and the holder's agent subject), so the stream, which captures
// agent subjects, keeps one copy of the message for its holder however often the route sends it.
// Two sends of one idempotency key through two routes - a second listener, which holds no record
// of the first one's confirmation - forward the envelope to the holder twice, and the stream
// stores that one copy.
func TestPublishRouteStoresOneCopyOfARoleForwardSentTwice(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const role = "stored-once"
	claimRoleFor(t, harness.registry, harness.sessions, "ses_one_copy", role, nil)
	frames := startStandIn(t, testnats.URL(t), "ses_one_copy")
	probe := exceptionProbe(t, harness.client)
	body := `{"topic":"` + contracts.RoleTopicPrefix + role + `","message":"twice over","idempotency_key":"stored-once-1"}`

	for send, deps := range []*listenerDeps{harness.publishDeps(t), harness.publishDeps(t)} {
		recorder, elapsed := publishThrough(deps, body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("send %d: status %d after %s, want 200; body %s", send+1, recorder.Code, elapsed, recorder.Body.String())
		}
	}
	for i, frame := range expectFrames(t, frames, 2) {
		if frame.DedupeKey != roleForwardDedupePrefix+"publish.stored-once-1" {
			t.Fatalf("forward %d: dedupe key %s, want %s", i+1, frame.DedupeKey, roleForwardDedupePrefix+"publish.stored-once-1")
		}
	}
	subject := contracts.LegacyAgentSubject("ses_one_copy")
	if count := storedForwards(t, harness.client, subject); count != 1 {
		t.Fatalf("the stream holds %d messages on %s after two forwards of publish.stored-once-1, want the one copy their Nats-Msg-Id keeps", count, subject)
	}
	noFurtherFrame(t, harness.client.Conn, "ses_one_copy", frames)
	noException(t, probe)
}

// A role-claim read that cannot finish, the server having stopped answering under a live
// connection, ends the send's first resolution at sendRequestBudget with the answer GET
// /v1/roles/<role> gives the same stalled read - the bus-unavailable 503 with Retry-After: 1,
// naming the read - rather than holding the sender past its window.
//
//nolint:paralleltest // it requires the 503 at sendRequestBudget (3.5 s) and inside 4.5 s, a bound one second past what it waits for.
func TestPublishRouteAnswersBusUnavailableWhenTheClaimReadStalls(t *testing.T) {
	srv, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	const role = "frozen-hub"
	claimRoleFor(t, registry, sessions, "ses_holder", role, nil)
	startStandIn(t, uri, "ses_holder")
	deps := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions})

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)
	recorder, elapsed := publishThrough(deps, `{"topic":"`+contracts.RoleTopicPrefix+role+`","message":"through a frozen hub"}`)
	if recorder.Code != http.StatusServiceUnavailable || elapsed < sendRequestBudget || elapsed > 4500*time.Millisecond {
		t.Fatalf("status %d after %s, want 503 at sendRequestBudget (%s) and inside 4.5s; body %s", recorder.Code, elapsed, sendRequestBudget, recorder.Body.String())
	}
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if !strings.HasPrefix(refusal.Error, busUnansweredPrefix) || !strings.Contains(refusal.Error, "read role "+role+"'s claim") {
		t.Fatalf("answer %s, want it to begin %q and name the claim read", recorder.Body.String(), busUnansweredPrefix)
	}
}

// A holder that does not advertise the payload's delivery mode is refused as /v1/messages/send
// refuses it, naming the holder, and is sent nothing.
func TestPublishRouteRefusesADeliveryModeTheHolderDoesNotAdvertise(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const role = "no-steer"
	claimRoleFor(t, harness.registry, harness.sessions, "ses_aside_only", role, []string{"aside"})
	frames := startStandIn(t, testnats.URL(t), "ses_aside_only")

	recorder, _ := publishThrough(harness.publishDeps(t), `{"topic":"`+contracts.RoleTopicPrefix+role+`","message":"steer now","payload":"{\"delivery\":{\"mode\":\"steer\"}}"}`)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", recorder.Code, recorder.Body.String())
	}
	if body := recorder.Body.String(); body != `{"error":"session ses_aside_only () does not advertise steer","reason":"capability","holder":"ses_aside_only"}`+"\n" {
		t.Fatalf("body %q", body)
	}
	noFurtherFrame(t, harness.client.Conn, "ses_aside_only", frames)
}

// A sender that holds the role itself is answered 200 and nothing is sent, to the holder or on the
// role lane, as the role lane skips an echo.
func TestPublishRouteSendsNothingToASenderHoldingTheRole(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const role = "self-held"
	claimRoleFor(t, harness.registry, harness.sessions, "ses_self", role, nil)
	frames := startStandIn(t, testnats.URL(t), "ses_self")
	lane, err := harness.client.Conn.SubscribeSync(contracts.RoleTopicPrefix + role)
	if err != nil {
		t.Fatalf("subscribe to the role lane: %v", err)
	}
	t.Cleanup(func() { _ = lane.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the lane probe: %v", err)
	}

	recorder, _ := publishThrough(harness.publishDeps(t), `{"topic":"`+contracts.RoleTopicPrefix+role+`","message":"note to self","source_session":"ses_self"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body %s", recorder.Code, recorder.Body.String())
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Holder != "ses_self" {
		t.Fatalf("answer %s (%v), want holder ses_self", recorder.Body.String(), err)
	}
	noFurtherFrame(t, harness.client.Conn, "ses_self", frames)
	nothingHeardBefore(t, lane, "the send on the role lane")
}

// A re-send under the key of a message its holder already confirmed is answered 200 and not
// forwarded again: the holder took it once.
func TestPublishRouteDoesNotForwardARepeatKeyItsHolderConfirmed(t *testing.T) {
	t.Parallel()
	harness, held := heldSessionHarness(t, setupPublishTestClient(t))
	const role = "repeat-key"
	claimRoleFor(t, harness.registry, harness.sessions, "ses_holder", role, nil)
	frames := startStandIn(t, testnats.URL(t), "ses_holder")
	deps := harness.publishDeps(t)
	deps.confirmed = dedupe.NewWithClock(10*time.Minute, held.Now)
	t.Cleanup(deps.confirmed.Stop)
	body := `{"topic":"` + contracts.RoleTopicPrefix + role + `","message":"once","idempotency_key":"repeat-1"}`

	first, _ := publishThrough(deps, body)
	if first.Code != http.StatusOK {
		t.Fatalf("first send: status %d, want 200; body %s", first.Code, first.Body.String())
	}
	expectFrames(t, frames, 1)
	repeat, _ := publishThrough(deps, body)
	if repeat.Code != http.StatusOK {
		t.Fatalf("repeat send: status %d, want 200; body %s", repeat.Code, repeat.Body.String())
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(repeat.Body.Bytes(), &answer); err != nil || answer.Holder != "ses_holder" || answer.DedupeKey != "publish.repeat-1" {
		t.Fatalf("repeat answer %s (%v), want holder ses_holder under publish.repeat-1", repeat.Body.String(), err)
	}
	noFurtherFrame(t, harness.client.Conn, "ses_holder", frames)
}

// A forward copy the stream stored on a session's agent subject reaches every listener's durable,
// which decides it as a message on that agent subject (storedForwardDelivery) and delivers it to
// nobody, so a session subscribed to the copy's own topic is not given the message a second time.
// The copy's session here has no record, so the durable waits once and then reports its wake,
// which takes two deliveries. A durable that acknowledged every stored forward copy at its first
// delivery, whatever its holder's state, left a holder whose process had ended never woken for it.
func TestDurableDecidesAStoredForwardCopyByItsSubjectAndDeliversNothing(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const topic = "notifications.team.stored-copy"
	harness.registerFanoutTarget(t, "ses_subscriber", topic, nil)
	consumer := "listener-forward-copy-" + id.New()
	subscription, err := startListenerSubscription(t.Context(), harness.client, consumer, harness.handler)
	if err != nil {
		t.Fatalf("start the durable: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })

	forwardCopy := listenerTestEnvelope(topic, "publish.stored-copy")
	publishTo(t, harness.client, contracts.LegacyAgentSubject("ses_self_subscribed"), forwardCopy)
	ctx := testwait.Context(t)
	testwait.Until(t, "the durable to acknowledge the stored copy", func() (*natsgo.ConsumerInfo, bool) {
		info, err := harness.client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("read the durable: %v", err)
		}
		return info, info.Delivered.Stream >= 1 && info.AckFloor.Stream >= info.Delivered.Stream && info.NumAckPending == 0
	})
	if harness.config.dedupeCache.Seen(forwardCopy.DedupeKey, "ses_subscriber") {
		t.Fatalf("the durable delivered the stored copy to the topic's subscriber, which is sent nothing for it")
	}
	if reports := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(reports) != 1 || reports[0].SessionID != "ses_self_subscribed" {
		t.Fatalf("want one wake line naming the copy's session ses_self_subscribed, which has no record, got %+v", reports)
	}
}
