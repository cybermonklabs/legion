package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const recipientSender = "ses_sender"

type recipientRig struct {
	*knownSessionRig
}

func newRecipientRig(t *testing.T) *recipientRig {
	t.Helper()
	url := testnats.URL(t)
	client := setupPublishTestClientOn(t, url)
	return recipientRigOver(t, newKnownSessionRigOn(t, client, url))
}

func recipientRigOver(t *testing.T, rig *knownSessionRig) *recipientRig {
	t.Helper()
	holdRouteBounds(rig.deps)
	holdRigDeliveryBounds(t, rig.sessionConsumerRig)
	return &recipientRig{knownSessionRig: rig}
}

func newRecipientRigOn(t *testing.T, client *bus.Client, url string) *recipientRig {
	t.Helper()
	return &recipientRig{knownSessionRig: newKnownSessionRigOn(t, client, url)}
}

func (rig *recipientRig) register(t *testing.T, sessionID string, topics []string) {
	t.Helper()
	rig.knownSessionRig.register(t, sessionID, map[string]any{"topics": topics, "title": "a counted session"})
}

func (rig *recipientRig) unsubscribe(t *testing.T, sessionID string, topics []string) {
	t.Helper()
	rig.post(t, "/v1/interests/unsubscribe", unsubscribeBody(t, sessionID, topics...))
}

func (rig *recipientRig) removeInterest(t *testing.T, sessionID string) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := rig.harness.registry.Remove(ctx, sessionID, nil, store.RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("remove %s's interests: %v", sessionID, err)
	}
	if interest, cached := rig.harness.registry.CachedInterest(sessionID); !cached || len(interest.Topics) != 0 {
		t.Fatalf("%s's interest row after the removal is %+v (held: %t), want it with no topics", sessionID, interest, cached)
	}
}

func TestAStoppedSessionsSubscriptionsEndOnlyByUnsubscribeOrDeregistration(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	holdRouteBounds(rig.deps)
	const (
		unsub      = "ses_stopped_unsubscribe"
		deregister = "ses_stopped_deregister"
		a          = "notifications.team.keep-a"
		b          = "notifications.team.keep-b"
	)
	for _, id := range []string{unsub, deregister} {
		rig.subscribe(t, consumerRegistration(id, "epoch", a, b))
		rig.deregister(t, id, "")
		rig.awaitNoConsumer(t, id)
	}
	reapFollowedSession(t, rig, unsub, deregister)
	get := func(id string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		rig.mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/interests/"+id, nil))
		return response
	}
	requireKept := func(id string, topics ...string) {
		t.Helper()
		response := get(id)
		var row struct {
			Stopped bool     `json:"stopped"`
			Topics  []string `json:"topics"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &row) != nil || !row.Stopped || !slices.Equal(row.Topics, topics) {
			t.Fatalf("GET /v1/interests/%s: %d %s; want a stopped row keeping %v", id, response.Code, response.Body, topics)
		}
	}
	requireKept(unsub, a, b)
	rig.deregister(t, unsub, "")
	requireKept(unsub, a, b)
	rig.post(t, "/v1/interests/unsubscribe", unsubscribeBody(t, unsub, b))
	requireKept(unsub, a)
	rig.post(t, "/v1/interests/unsubscribe", unsubscribeBody(t, unsub, a))
	requireKept(unsub)

	requireKept(deregister, a, b)
	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+deregister, nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/interests/%s: %d %s", deregister, response.Code, response.Body)
	}
	requireKept(deregister)
}

func (rig *recipientRig) publish(t *testing.T, topic, key string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{
		"topic":           topic,
		"message":         "who is listening",
		"idempotency_key": key,
		"source_session":  recipientSender,
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder, elapsed := publishThrough(rig.deps, string(body))
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish on %s: status %d after %s; body %s", topic, recorder.Code, elapsed, recorder.Body.String())
	}
	return recorder
}

func (rig *recipientRig) storeSessionEntryOf(t *testing.T, sessionID, topic string, heartbeat time.Time, want session.State) {
	t.Helper()
	if _, err := rig.harness.registry.UpsertWithin(testwait.Context(t), store.Interest{SessionID: sessionID, MachineID: "other-machine"}, []string{topic}, nil); err != nil {
		t.Fatalf("register %s's interest: %v", sessionID, err)
	}
	storeSessionHeartbeat(t, rig.harness.client, sessionID, heartbeat)
	testwait.Until(t, fmt.Sprintf("%s to read %s in the session cache", sessionID, want), func() (session.State, bool) {
		_, state := rig.harness.sessions.Lookup(sessionID)
		return state, state == want
	})
	if record, known := rig.known.Get(sessionID); known {
		t.Fatalf("%s has the known-session record %#v, so it is not the older listener's session", sessionID, record)
	}
}

func assertCounts(t *testing.T, recorder *httptest.ResponseRecorder, wantTotal, wantConnected int) {
	t.Helper()
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if answer.Recipients == nil || answer.RecipientsConnected == nil {
		t.Fatalf("answer %s, want recipients %d and recipients_connected %d", recorder.Body.String(), wantTotal, wantConnected)
	}
	if *answer.Recipients != wantTotal || *answer.RecipientsConnected != wantConnected {
		t.Fatalf("answer %s, want recipients %d and recipients_connected %d", recorder.Body.String(), wantTotal, wantConnected)
	}
}

func assertNoCounts(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	for _, key := range []string{"recipients", "recipients_connected"} {
		if raw, carried := answer[key]; carried {
			t.Fatalf("the answer carries %s: %s; want the key left out entirely, body %s", key, raw, recorder.Body.String())
		}
	}
}

func assertRecipientsAlone(t *testing.T, recorder *httptest.ResponseRecorder, wantTotal int) {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if total, carried := answer["recipients"]; !carried || string(total) != strconv.Itoa(wantTotal) {
		t.Fatalf("answer %s, want recipients %d", recorder.Body.String(), wantTotal)
	}
	if raw, carried := answer["recipients_connected"]; carried {
		t.Fatalf("the answer carries recipients_connected: %s; want the key left out entirely, body %s", raw, recorder.Body.String())
	}
}

type countedCopy interface {
	kvCache
	Servable() error
}

func (rig *recipientRig) watchCopiesOn(t *testing.T, clock *listenerClock) map[string]countedCopy {
	t.Helper()
	replaceWatcher(t, rig.harness.registry, "watcher", "interest registry", unwrappedKV, kvwatch.WithNow(clock.Now), kvwatch.WithRequestWait(untilGiveUp(t)))
	replaceWatcher(t, rig.harness.sessions, "watcher", "session registry", unwrappedKV, kvwatch.WithNow(clock.Now), kvwatch.WithRequestWait(untilGiveUp(t)))
	copies := map[string]countedCopy{"interest": rig.harness.registry, "session": rig.harness.sessions}
	awaitCopiesServable(t, copies, "the interest and session copies to complete their first reads")
	return copies
}

func awaitCopiesServable(t *testing.T, copies map[string]countedCopy, what string) {
	t.Helper()
	testwait.Until(t, what, func() (map[string]error, bool) {
		answers := make(map[string]error, len(copies))
		servable := true
		for name, cache := range copies {
			answers[name] = cache.Servable()
			servable = servable && answers[name] == nil
		}
		return answers, servable
	})
}

func TestAPublishCountsEverySessionTheTopicIsForOtherThanItsSender(t *testing.T) {
	t.Parallel()
	rig := newRecipientRig(t)
	const topic = "notifications.team.recipient-count"
	if !bus.StreamCaptures(topic) {
		t.Fatalf("no stream subject captures %s, so a publish on it is refused and this test covers nothing", topic)
	}

	rig.register(t, recipientSender, []string{topic})
	assertCounts(t, rig.publish(t, topic, "count-0"), 0, 0)

	rig.register(t, "ses_both", []string{topic})
	if _, known := rig.known.Get("ses_both"); !known {
		t.Fatal("ses_both has no known-session record, so the count has only one store to dedupe")
	}
	if _, cached := rig.harness.registry.CachedInterest("ses_both"); !cached {
		t.Fatal("ses_both has no interest row, so the count has only one store to dedupe")
	}
	assertCounts(t, rig.publish(t, topic, "count-1"), 1, 1)

	rig.storeSessionEntryOf(t, "ses_row_only", topic, rig.harness.sessionClock.Now(), session.Live)

	rig.storeSessionEntryOf(t, "ses_unresponsive", topic, rig.harness.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)), session.Unresponsive)

	rig.register(t, "ses_stopped", []string{topic})
	rig.clock.Advance(21 * time.Minute)
	rig.stop(t, "ses_stopped")
	rig.removeInterest(t, "ses_stopped")
	if _, known := rig.known.Get("ses_stopped"); !known {
		t.Fatal("the clean stop took ses_stopped's known-session record, so nothing is left to count it by")
	}

	assertCounts(t, rig.publish(t, topic, "count-4"), 4, 2)

	const stoppedFollower = "ses_stopped_interest_only"
	if _, err := rig.harness.registry.UpsertWithin(testwait.Context(t), store.Interest{SessionID: stoppedFollower, MachineID: "test-machine"}, []string{topic}, nil); err != nil {
		t.Fatalf("write %s's interest: %v", stoppedFollower, err)
	}
	reapFollowedSession(t, rig.sessionConsumerRig, stoppedFollower)
	assertCounts(t, rig.publish(t, topic, "count-5"), 5, 2)

	const slack = "notifications.slack.channel.c-recipient-count"
	if !bus.StreamCaptures(slack) {
		t.Fatalf("no stream subject captures %s, so this part covers nothing", slack)
	}
	rig.register(t, recipientSender, []string{topic, slack})
	rig.register(t, "ses_watcher", []string{slack})
	assertCounts(t, rig.publish(t, slack, "stream-1"), 1, 1)
}

func TestASessionThatUnsubscribesStopsBeingCounted(t *testing.T) {
	t.Parallel()
	rig := newRecipientRig(t)
	const topic = "notifications.slack.channel.c-unsubscribed-count"
	if !bus.StreamCaptures(topic) {
		t.Fatalf("no stream subject captures %s, so this test no longer covers the stream-captured branch", topic)
	}

	rig.register(t, recipientSender, []string{topic})
	rig.register(t, "ses_leaver", []string{topic})
	assertCounts(t, rig.publish(t, topic, "unsubscribed-1"), 1, 1)

	rig.clock.Advance(session.KnownSessionRefreshAge + time.Minute)
	rig.unsubscribe(t, "ses_leaver", []string{topic})
	if interest, cached := rig.harness.registry.CachedInterest("ses_leaver"); cached && slices.Contains(interest.Topics, topic) {
		t.Fatalf("ses_leaver's interest row still holds %q, so the unsubscribe did not take it", topic)
	}
	if record, known := rig.known.Get("ses_leaver"); known && slices.Contains(record.Topics, topic) {
		t.Errorf("ses_leaver's known-session record still holds the unsubscribed %q: its topics are %v", topic, record.Topics)
	}
	assertCounts(t, rig.publish(t, topic, "unsubscribed-2"), 0, 0)

	rig.stop(t, "ses_leaver")
	assertCounts(t, rig.publish(t, topic, "unsubscribed-3"), 0, 0)
}

func TestAPublishToARoleTopicCarriesNeitherCount(t *testing.T) {
	t.Parallel()
	rig := newRecipientRig(t)
	const role = "recipient-count-holder"
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, "ses_holder", role, nil)
	startStandIn(t, rig.url, "ses_holder")
	if !rig.known.Opened() {
		t.Fatal("the known-session store does not answer, so this test is the one with no store")
	}

	recorder := rig.publish(t, contracts.RoleTopicPrefix+role, "role-1")
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
	}
	if answer.Holder != "ses_holder" {
		t.Fatalf("answer %s, want the holder ses_holder", recorder.Body.String())
	}
	assertNoCounts(t, recorder)
}

func TestAListenerWithNoKnownSessionStoreCarriesNeitherCount(t *testing.T) {
	t.Parallel()
	rig := newRecipientRig(t)
	const topic = "notifications.team.degraded-count"
	rig.register(t, "ses_subscriber", []string{topic})
	assertCounts(t, rig.publish(t, topic, "degraded-0"), 1, 1)

	rig.deps.known = nil
	assertNoCounts(t, rig.publish(t, topic, "degraded-1"))
}

func TestAPublishCountsOnlyFromCopiesThatCanBeServed(t *testing.T) {
	t.Parallel()
	for _, stale := range []string{"session", "interest"} {
		t.Run(stale+" copy", func(t *testing.T) {
			t.Parallel()
			rig := newRecipientRig(t)
			clock := &listenerClock{now: time.Now()}
			copies := rig.watchCopiesOn(t, clock)
			const topic = "notifications.team.servable-count"
			rig.register(t, recipientSender, []string{topic})
			rig.register(t, "ses_counted_a", []string{topic})
			rig.register(t, "ses_counted_b", []string{topic})
			assertCounts(t, rig.publish(t, topic, "servable"), 2, 2)

			copies[stale].Disconnected()
			clock.Advance(staleBound)
			assertCounts(t, rig.publish(t, topic, "inside-the-bound"), 2, 2)

			clock.Advance(time.Second)
			if !rig.known.Opened() {
				t.Fatal("the known-session store stopped answering, so an absent count below would be its own")
			}
			for name, cache := range copies {
				if err := cache.Servable(); (err == nil) == (name == stale) {
					t.Fatalf("past the %s copy's stale bound the %s copy answers Servable() = %v; want the %s copy alone not servable", stale, name, err, stale)
				}
			}
			if stale == "session" {
				assertRecipientsAlone(t, rig.publish(t, topic, "past-the-bound"), 2)
			} else {
				assertNoCounts(t, rig.publish(t, topic, "past-the-bound"))
			}

			if err := copies[stale].Rewatch(testwait.Context(t), rig.harness.client.Conn); err != nil {
				t.Fatalf("read the %s bucket again: %v", stale, err)
			}
			awaitCopiesServable(t, copies, "the "+stale+" copy to be served once it read its bucket again")
			assertCounts(t, rig.publish(t, topic, "read-again"), 2, 2)
		})
	}
}

func TestAHundredPublishesSendNoJetStreamAPIRequest(t *testing.T) {
	t.Parallel()
	rig := recipientRigOver(t, newQuietKnownSessionRig(t))
	const topic = "notifications.team.recipient-count-api-free"
	rig.register(t, recipientSender, []string{topic})
	rig.register(t, "ses_stopped", []string{topic})
	rig.stop(t, "ses_stopped")
	rig.removeInterest(t, "ses_stopped")
	rig.storeSessionEntryOf(t, "ses_row_only", topic, rig.harness.sessionClock.Now(), session.Live)
	assertCounts(t, rig.publish(t, topic, "api-free-warm"), 2, 1)

	probe := watchJetStreamAPI(t, rig.url, rig.harness.client.Conn, "$JS.API.CONSUMER.>", "$JS.API.STREAM.INFO.>")
	for i := range 100 {
		assertCounts(t, rig.publish(t, topic, "api-free-"+strconv.Itoa(i)), 2, 1)
	}

	if calls := probe.callsBeforeControl(t, rig.harness.client.JS()); len(calls) > 0 {
		t.Fatalf("100 publishes sent %d JetStream API requests: %v", len(calls), calls)
	}
}

type jetStreamAPIProbe struct {
	messages chan *natsgo.Msg
	prefix   string
}

const jetStreamAPIControlStream = "JETSTREAM_API_PROBE_CONTROL"

const jetStreamAPISubjects = "$JS.API.>"

func watchJetStreamAPI(t *testing.T, uri string, conn *natsgo.Conn, subjects ...string) *jetStreamAPIProbe {
	t.Helper()
	for _, subject := range subjects {
		if !subjectMatches(jetStreamAPISubjects, subject) {
			t.Fatalf("watch %s: the probe takes the calls on %s alone", subject, jetStreamAPISubjects)
		}
	}
	probe := &jetStreamAPIProbe{messages: make(chan *natsgo.Msg, 1<<16), prefix: jetStreamInboxPrefix(t, conn)}
	done := t.Context().Done()
	watcher := testnats.Connect(t, uri)
	t.Cleanup(watcher.Close)
	subscription, err := watcher.Subscribe(jetStreamAPISubjects, func(msg *natsgo.Msg) {
		if !strings.HasPrefix(msg.Reply, probe.prefix) || !slices.ContainsFunc(subjects, func(subject string) bool { return subjectMatches(subject, msg.Subject) }) {
			return
		}
		select {
		case probe.messages <- msg:
		case <-done:
		}
	})
	if err != nil {
		t.Fatalf("watch %s: %v", jetStreamAPISubjects, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := subscription.SetPendingLimits(-1, -1); err != nil {
		t.Fatalf("lift the JetStream API probe's pending limits: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the JetStream API probe: %v", err)
	}
	return probe
}

func (p *jetStreamAPIProbe) callsBeforeControl(t *testing.T, js natsgo.JetStreamContext) []string {
	t.Helper()
	if _, err := js.StreamInfo(jetStreamAPIControlStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the probe's control call answered %v, want %v", err, natsgo.ErrStreamNotFound)
	}
	subject := "$JS.API.STREAM.INFO." + jetStreamAPIControlStream
	var before []string
	end := testwait.Now().Add(listenerWaitBound(t))
	for {
		msg, ok := testwait.Within(p.messages, end.Sub(testwait.Now()))
		if !ok || !testwait.Now().Before(end) {
			t.Fatalf("the probe did not see the control call on %s, without which it watches nothing", subject)
		}
		if !strings.HasPrefix(msg.Reply, p.prefix) {
			continue
		}
		if msg.Subject == subject {
			return before
		}
		before = append(before, msg.Subject)
	}
}

func jetStreamInboxPrefix(t *testing.T, conn *natsgo.Conn) string {
	t.Helper()
	inbox := conn.NewRespInbox()
	cut := strings.LastIndex(inbox, ".")
	if cut < 0 {
		t.Fatalf("the connection's response inbox %q has no prefix to watch by", inbox)
	}
	return inbox[:cut+1]
}
