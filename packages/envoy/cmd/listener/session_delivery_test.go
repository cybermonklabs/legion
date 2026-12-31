package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

type sessionConsumerRig struct {
	harness   listenerDeliveryHarness
	deps      *listenerDeps
	mux       *http.ServeMux
	consumers *bus.SessionConsumers
}

func newSessionConsumerRig(t *testing.T, sessionOptions ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return newSessionConsumerRigOn(t, client, url, sessionOptions...)
}

func newSessionConsumerRigOn(t *testing.T, client *bus.Client, url string, sessionOptions ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	return newSessionConsumerRigAt(t, client, url, nil, sessionOptions...)
}

func newSessionConsumerRigAt(t *testing.T, client *bus.Client, url string, now func() time.Time, sessionOptions ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	return newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, now, sessionOptions...)
}

func newSessionConsumerRigWithConnections(t *testing.T, client *bus.Client, observerURL, deliveryURL string, observerOptions, deliveryOptions []bus.ConnectOption, sessionOptions ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	return newSessionConsumerRigWithConnectionsAt(t, client, observerURL, deliveryURL, observerOptions, deliveryOptions, nil, sessionOptions...)
}

func newSessionConsumerRigWithConnectionsAt(t *testing.T, client *bus.Client, observerURL, deliveryURL string, observerOptions, deliveryOptions []bus.ConnectOption, now func() time.Time, sessionOptions ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	return newSessionConsumerRigOnHarness(t, newListenerDeliveryHarnessAt(t, client, now, nil, sessionOptions...), observerURL, deliveryURL, observerOptions, deliveryOptions)
}

func newSessionConsumerRigOnHarness(t *testing.T, harness listenerDeliveryHarness, observerURL, deliveryURL string, observerOptions, deliveryOptions []bus.ConnectOption) *sessionConsumerRig {
	t.Helper()
	client := harness.client
	delivery, err := connectSessionDelivery([]string{deliveryURL},
		inactiveThresholdFor(harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, harness.config.logger, append(heldClient(t, bus.WithConsumerNames(client.ConsumerNames())), deliveryOptions...)...)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	observer, err := bus.ConnectSessionConsumers([]string{observerURL}, 0, nil, append(heldClient(t), observerOptions...)...)
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(observer.Close)
	delivery.relay = &recordingRelay{}
	awaitConsumerDeletesAtEnd(t, delivery)
	deps := holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, consumers: delivery, delivery: &harness.config})
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "test-machine", harness.config.logger)
	return &sessionConsumerRig{harness: harness, deps: deps, mux: mux, consumers: observer}
}

type subscribeAnswer struct {
	raw      string
	Warnings []string `json:"warnings"`
	Delivery *struct {
		Mode          string `json:"mode"`
		Subject       string `json:"subject"`
		StreamID      string `json:"stream_id"`
		Gap           *bool  `json:"gap"`
		ConsumerStart uint64 `json:"consumer_start"`
	} `json:"delivery"`
}

type subscribeRefusal struct {
	raw    string
	status int
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

func (rig *sessionConsumerRig) post(t *testing.T, path, body string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST %s %s: status %d: %s", path, body, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func (rig *sessionConsumerRig) subscribe(t *testing.T, body string) subscribeAnswer {
	t.Helper()
	answer := subscribeAnswer{raw: rig.post(t, "/v1/interests/subscribe", body)}
	if err := json.Unmarshal([]byte(answer.raw), &answer); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", answer.raw, err)
	}
	return answer
}

func (rig *sessionConsumerRig) refusedSubscribe(t *testing.T, body string) subscribeRefusal {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
	refusal := subscribeRefusal{raw: recorder.Body.String(), status: recorder.Code}
	if recorder.Code == http.StatusOK {
		t.Fatalf("POST /v1/interests/subscribe %s was taken: %s", body, refusal.raw)
	}
	if err := json.Unmarshal([]byte(refusal.raw), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", refusal.raw, err)
	}
	return refusal
}

func (r subscribeRefusal) requireRefused(t *testing.T, status int, reason string) {
	t.Helper()
	if r.status != status || r.Reason != reason {
		t.Fatalf("refusal %d %s, want %d with reason %s", r.status, r.raw, status, reason)
	}
	if r.Error == "" {
		t.Fatalf("refusal %s carries no error sentence", r.raw)
	}
}

func (rig *sessionConsumerRig) requireNothingWritten(t *testing.T, sessionID string) {
	t.Helper()
	if interest, err := rig.harness.registry.Get(context.Background(), sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("interest row of %s: %+v (%v), want none", sessionID, interest, err)
	}
	if entry, err := rig.harness.sessions.Get(sessionID); err == nil {
		t.Fatalf("session entry of %s: %+v, want none", sessionID, entry)
	}
}

func (rig *sessionConsumerRig) streamID(t *testing.T) string {
	t.Helper()
	id, err := rig.consumers.StreamID(context.Background())
	if err != nil {
		t.Fatalf("read the stream id: %v", err)
	}
	return id
}

func (rig *sessionConsumerRig) filters(t *testing.T, sessionID string) []string {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	slices.Sort(filters)
	return filters
}

func (rig *sessionConsumerRig) startSeq(t *testing.T, sessionID string) uint64 {
	t.Helper()
	info, err := rig.consumers.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return info.Config.OptStartSeq
}

func (rig *sessionConsumerRig) awaitPending(t *testing.T, sessionID string, want uint64) {
	t.Helper()
	rig.awaitCount(t, sessionID, want, false)
}

func (rig *sessionConsumerRig) awaitHeld(t *testing.T, sessionID string, want uint64) {
	t.Helper()
	rig.awaitCount(t, sessionID, want, true)
}

func (rig *sessionConsumerRig) awaitCount(t *testing.T, sessionID string, want uint64, withDelivered bool) {
	t.Helper()
	what := fmt.Sprintf("the consumer of %s to have %d pending", sessionID, want)
	if withDelivered {
		what += " or delivered and unacked"
	}
	ctx := testwait.Context(t)
	testwait.Until(t, what, func() (string, bool) {
		info, err := rig.consumers.Info(ctx, sessionID)
		if err != nil {
			return err.Error(), false
		}
		count := info.NumPending
		if withDelivered {
			count += uint64(info.NumAckPending)
		}
		return fmt.Sprintf("%d pending, %d delivered and unacked (start %d, delivered %d, filters %v)",
			info.NumPending, info.NumAckPending, info.Config.OptStartSeq, info.Delivered.Stream, info.Config.FilterSubjects), count == want
	})
}

func (rig *sessionConsumerRig) store(t *testing.T, subject string) uint64 {
	t.Helper()
	ack, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "session-consumer-"+subject)))
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (rig *sessionConsumerRig) entry(t *testing.T, sessionID string) session.SessionEntry {
	t.Helper()
	entry, err := rig.harness.sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the session entry of %s: %v", sessionID, err)
	}
	return entry
}

func TestSessionConsumerRegistrationAnswersConsumerModeAndFiltersOnStoredFollowedTopics(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_consumer"

	answer := rig.subscribe(t, `{"session_id":"ses_consumer","self_subscribed":true,
		"topics":["notifications.dispatch.issue.A.>","notifications.team.deploy"],
		"delivery":{"consumer":true,"epoch":"epoch-1"}}`)

	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	if answer.Delivery.Subject != "notifications.envoy.deliver."+sessionID {
		t.Fatalf("relay subject %q, want notifications.envoy.deliver.%s", answer.Delivery.Subject, sessionID)
	}
	if answer.Delivery.StreamID == "" || answer.Delivery.StreamID != rig.streamID(t) {
		t.Fatalf("stream id %q, want the stream's %q", answer.Delivery.StreamID, rig.streamID(t))
	}
	if answer.Delivery.Gap == nil || *answer.Delivery.Gap {
		t.Fatalf("answer %s, want gap false", answer.raw)
	}
	want := []string{
		"notifications.agent.*." + sessionID, "notifications.agent." + sessionID, "notifications.dispatch.agent.*." + sessionID,
		"notifications.dispatch.issue.A.>", "notifications.envoy.brokerwake." + sessionID, "notifications.envoy.notice.*." + sessionID,
		"notifications.github._._.merge_state." + sessionID + ".>", "notifications.team.deploy",
	}
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v (the stream stores a team topic, so the session's consumer carries it)", got, want)
	}
	if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer || entry.Epoch != "epoch-1" {
		t.Fatalf("session entry %+v, want consumer delivery at epoch-1", entry)
	}
}

func TestSessionConsumerFollowAddedBySecondRegistrationIsInTheFilterWhenItAnswers(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_follow"
	rig.subscribe(t, `{"session_id":"ses_follow","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"e"}}`)

	answer := rig.subscribe(t, `{"session_id":"ses_follow","self_subscribed":true,
		"topics":["notifications.dispatch.issue.B.>"],"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.store(t, "notifications.dispatch.issue.B.comment")
	rig.store(t, "notifications.dispatch.issue.C.comment")

	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	rig.awaitPending(t, sessionID, 1)
}

func TestSessionConsumerFiltersOnTheControllerNoticeLaneOfTheRoleItHolds(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		sessionID = "ses_controller"
		role      = "legion-ACME-controller"
		lane      = "notifications.legion.ACME.controller"
	)
	claimRoles(t, rig.harness.registry, sessionID, role)
	registration := `{"session_id":"ses_controller","self_subscribed":true,
		"topics":["notifications.legion.ACME.controller"],"delivery":{"consumer":true,"epoch":"e"}}`
	rig.subscribe(t, registration)

	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), []string{lane})
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v: the lane the controller registered must be in them", got, want)
	}

	rig.store(t, lane)
	rig.store(t, "notifications.legion.OTHER.controller")
	answer := rig.subscribe(t, registration)
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	rig.awaitPending(t, sessionID, 1)
}

func TestSessionConsumerKeepsTheControllerNoticeLaneAHeartbeatOmits(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		sessionID = "ses_controller_heartbeat"
		role      = "legion-ACME-controller"
		lane      = "notifications.legion.ACME.controller"
	)
	claimRoles(t, rig.harness.registry, sessionID, role)
	rig.subscribe(t, `{"session_id":"ses_controller_heartbeat","self_subscribed":true,
		"topics":["notifications.legion.ACME.controller"],"delivery":{"consumer":true,"epoch":"e"}}`)

	rig.subscribe(t, `{"session_id":"ses_controller_heartbeat","self_subscribed":true,
		"topics":[],"delivery":{"consumer":true,"epoch":"e"}}`)

	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row: %v", err)
	}
	if !slices.Contains(stored.Topics, lane) {
		t.Fatalf("stored topics %v, want the lane %s the holder registered", stored.Topics, lane)
	}
	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), sessionConsumerFilter(sessionID, stored.Topics))
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v: the filter and the stored row must name one set after a heartbeat that omits the lane", got, want)
	}
	rig.store(t, lane)
	rig.awaitPending(t, sessionID, 1)
}

func TestSessionConsumerFiltersAgainWhenItsWriteLosesTheCompareAndSwap(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	other := newSessionConsumerRig(t)
	const (
		sessionID = "ses_cas_refilter"
		followed  = "notifications.dispatch.issue.CAS-1.>"
		added     = "notifications.dispatch.issue.CAS-2.>"
	)
	heartbeat := `{"session_id":"` + sessionID + `","self_subscribed":true,
		"topics":["` + followed + `"],"delivery":{"consumer":true,"epoch":"e"}}`
	subscribe := `{"session_id":"` + sessionID + `","self_subscribed":true,
		"topics":["` + followed + `","` + added + `"],"delivery":{"consumer":true,"epoch":"e"}}`
	rig.subscribe(t, heartbeat)
	freezeRegistrationBudgets(rig.deps, other.deps)

	fired := false
	rig.deps.consumers.beforeRegister = func() {
		if fired {
			return
		}
		fired = true
		other.subscribe(t, subscribe)
	}
	rig.subscribe(t, heartbeat)
	rig.deps.consumers.beforeRegister = nil

	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row: %v", err)
	}
	if !slices.Contains(stored.Topics, added) {
		t.Fatalf("stored topics %v, want the topic %s the second registration was answered 200 for", stored.Topics, added)
	}
	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), sessionConsumerFilter(sessionID, stored.Topics))
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v: a registration that re-plans after a lost compare-and-swap must filter on the plan it stores", got, want)
	}
	rig.store(t, "notifications.dispatch.issue.CAS-2.comment")
	rig.awaitPending(t, sessionID, 1)
}

func TestSessionConsumerCarriesTheGapAndTheUnsubscribeAcrossARefusedWrite(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const (
		sessionID = "ses_gap_carry"
		kept      = "notifications.dispatch.issue.GAP-1.>"
		dropped   = "notifications.dispatch.issue.GAP-2.>"
	)
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{kept, dropped}); err != nil {
		t.Fatalf("seed the session's interest row: %v", err)
	}
	gone := []uint64{rig.store(t, kept), rig.store(t, kept)}
	rig.store(t, kept)
	for _, seq := range gone {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete the stored message at %d: %v", seq, err)
		}
	}
	registration := `{"session_id":"` + sessionID + `","self_subscribed":true,"topics":["` + kept + `"],
		"delivery":{"consumer":true,"epoch":"e","resume":{"stream_id":"` + rig.streamID(t) + `","seq":` + jsonUint(gone[0]) + `}}}`
	freezeRegistrationBudgets(rig.deps)

	fired := false
	rig.deps.consumers.beforeRegister = func() {
		if fired {
			return
		}
		fired = true
		if _, err := rig.harness.registry.Remove(context.Background(), sessionID, []string{dropped}, store.RoleReleaseAuthority{}, nil); err != nil {
			t.Errorf("unsubscribe from %s: %v", dropped, err)
		}
	}
	answer := rig.subscribe(t, registration)
	rig.deps.consumers.beforeRegister = nil

	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Fatalf("answer %s, want gap true: the pass that created the consumer found one, and the re-plan must not drop it", answer.raw)
	}
	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row: %v", err)
	}
	if slices.Contains(stored.Topics, dropped) {
		t.Fatalf("stored topics %v; the unsubscribe removed %s, so the registration must not write it back", stored.Topics, dropped)
	}
	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), sessionConsumerFilter(sessionID, stored.Topics))
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v: the filter is the plan that was stored", got, want)
	}
}

func TestSessionConsumerRefusesARegistrationEveryPlanOfWhichIsOutrun(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_exhausted"
	freezeRegistrationBudgets(rig.deps)

	passes := 0
	rig.deps.consumers.beforeRegister = func() {
		passes++
		topic := fmt.Sprintf("notifications.dispatch.issue.OUTRUN-%d.>", passes)
		if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
			t.Errorf("store %s under the registration's plan: %v", topic, err)
		}
	}
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(`{"session_id":"`+sessionID+`","self_subscribed":true,"topics":["notifications.team.outrun"],"delivery":{"consumer":true,"epoch":"e"}}`)))
	rig.deps.consumers.beforeRegister = nil

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", recorder.Code, recorder.Body.String())
	}
	if passes != 3 {
		t.Fatalf("the registration made %d plans, want 3", passes)
	}
	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row: %v", err)
	}
	if slices.Contains(stored.Topics, "notifications.team.outrun") {
		t.Fatalf("stored topics %v, want none of the refused registration's own", stored.Topics)
	}
}

func TestSessionConsumerOverlappingFollowsAreAccepted(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_overlap"

	answer := rig.subscribe(t, `{"session_id":"ses_overlap","self_subscribed":true,
		"topics":["notifications.dispatch.issue.A.>","notifications.dispatch.>"],"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.store(t, "notifications.dispatch.issue.A.comment")

	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	want := []string{
		"notifications.agent.*." + sessionID, "notifications.agent." + sessionID, "notifications.dispatch.>",
		"notifications.envoy.brokerwake." + sessionID, "notifications.envoy.notice.*." + sessionID, "notifications.github._._.merge_state." + sessionID + ".>",
		"private.*.notifications.dispatch.record.>",
	}
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters %v, want %v", got, want)
	}
	rig.awaitPending(t, sessionID, 1)
}

func TestSessionConsumerResumePointOfTheCurrentStreamSeedsTheNewConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	rig.store(t, contracts.LegacyAgentSubject("ses_bystander"))
	resumed := rig.store(t, contracts.LegacyAgentSubject("ses_resumed"))
	foreign := rig.store(t, contracts.LegacyAgentSubject("ses_foreign"))

	current := rig.subscribe(t, `{"session_id":"ses_resumed","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e","resume":{"stream_id":"`+rig.streamID(t)+`","seq":`+jsonUint(resumed-1)+`}}}`)
	other := rig.subscribe(t, `{"session_id":"ses_foreign","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e","resume":{"stream_id":"another-stream","seq":`+jsonUint(foreign-1)+`}}}`)

	if current.Delivery == nil || current.Delivery.Mode != "consumer" || other.Delivery == nil || other.Delivery.Mode != "consumer" {
		t.Fatalf("answers %s and %s, want delivery mode consumer", current.raw, other.raw)
	}
	if start := rig.startSeq(t, "ses_resumed"); start != resumed {
		t.Fatalf("the consumer of ses_resumed starts at %d, want %d, the sequence after its resume point", start, resumed)
	}
	if start := rig.startSeq(t, "ses_foreign"); start != foreign {
		t.Fatalf("the consumer of ses_foreign starts at %d, want %d, the first message stored for it", start, foreign)
	}
	rig.awaitPending(t, "ses_resumed", 1)
	rig.awaitPending(t, "ses_foreign", 1)
}

func TestSessionConsumerResumePointAtZeroOfTheCurrentStreamDeliversFromTheFirstSequence(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_resumed_at_zero"
	agent := contracts.LegacyAgentSubject(sessionID)
	var stored []contracts.Envelope
	for want := uint64(1); want <= 3; want++ {
		item, seq := rig.storeEvent(t, agent)
		if seq != want {
			t.Fatalf("the stream stored the session's message %d at sequence %d, want %d", want, seq, want)
		}
		stored = append(stored, item)
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)

	answer := rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e","resume":{"stream_id":"`+rig.streamID(t)+`","seq":0}}}`)

	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" || answer.Delivery.Gap == nil || *answer.Delivery.Gap {
		t.Fatalf("answer %s, want delivery mode consumer with gap false", answer.raw)
	}
	if start := rig.startSeq(t, sessionID); start != 1 {
		t.Fatalf("the consumer of %s starts at %d, want 1, the sequence after its resume point at 0", sessionID, start)
	}
	if start := rig.entry(t, sessionID).ConsumerStart; start != 1 {
		t.Fatalf("the session entry of %s records consumer start %d, want 1", sessionID, start)
	}
	frames := standIn.receive(t, len(stored))
	requireFrames(t, frames, stored...)
	if frames[0].seq != 1 {
		t.Fatalf("the first frame carries stream sequence %d, want 1: %v", frames[0].seq, frameEvents(frames))
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

func TestSessionConsumerRegistrationWithoutAUsableResumePointStartsAtWhatIsStoredForTheSession(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	sessions := []struct{ sessionID, resume string }{
		{"ses_no_resume", ``},
		{"ses_resume_without_seq", `,"resume":{"stream_id":"` + rig.streamID(t) + `"}`},
		{"ses_resume_of_another_stream", `,"resume":{"stream_id":"another-stream","seq":0}`},
	}
	stored := map[string]uint64{}
	for _, registration := range sessions {
		stored[registration.sessionID] = rig.store(t, contracts.LegacyAgentSubject(registration.sessionID))
	}

	for _, registration := range sessions {
		answer := rig.subscribe(t, `{"session_id":"`+registration.sessionID+`","self_subscribed":true,"topics":[],
			"delivery":{"consumer":true,"epoch":"e"`+registration.resume+`}}`)
		if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
			t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
		}
		if start := rig.startSeq(t, registration.sessionID); start != stored[registration.sessionID] {
			t.Fatalf("the consumer of %s starts at %d, want %d, the first message stored for it",
				registration.sessionID, start, stored[registration.sessionID])
		}
		rig.awaitPending(t, registration.sessionID, 1)
	}
}

func TestSessionConsumerRegistrationWithNothingStoredForTheSessionStartsAtTheStreamsEnd(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID, topic = "ses_nothing_stored", "notifications.team.deploy-squad"
	end := rig.store(t, topic)

	answer := rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":["`+topic+`"],
		"delivery":{"consumer":true,"epoch":"e"}}`)
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}
	if start := rig.startSeq(t, sessionID); start != end+1 {
		t.Fatalf("the consumer of %s starts at %d, want %d, the stream's end", sessionID, start, end+1)
	}
	rig.awaitPending(t, sessionID, 0)
}

func TestSessionConsumerABrandNewSessionReceivesAMessageStoredForItBeforeItRegistered(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_brand_new_sweep"
	agent := contracts.LegacyAgentSubject(sessionID)

	stored, _ := rig.storeEvent(t, agent)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)

	answer := rig.subscribe(t, consumerRegistration(sessionID, "e"))
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}

	requireFrames(t, standIn.receive(t, 1), stored)
	rig.noneThroughMarker(t, standIn, sessionID)
}

func jsonUint(n uint64) string {
	encoded, _ := json.Marshal(n)
	return string(encoded)
}

func TestSessionConsumerInvalidSessionIDIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)

	refusal := rig.refusedSubscribe(t, `{"session_id":"ses.dotted","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"e"}}`)

	refusal.requireRefused(t, http.StatusConflict, "invalid_session_id")
	rig.requireNothingWritten(t, "ses.dotted")
}

func TestSessionConsumerRegistrationWithoutDeliveryIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)

	refusal := rig.refusedSubscribe(t, `{"session_id":"ses_plain","self_subscribed":true,"topics":["notifications.dispatch.issue.A.>"]}`)

	refusal.requireRefused(t, http.StatusConflict, "not_requested")
	if !strings.Contains(refusal.Error, "a client naming no plugin") {
		t.Fatalf("refusal %q does not say the client named no plugin", refusal.Error)
	}
	if _, err := rig.consumers.Info(context.Background(), "ses_plain"); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("consumer of ses_plain: %v, want none", err)
	}
	rig.requireNothingWritten(t, "ses_plain")
}

func TestSessionConsumerRegistrationAskingForNoConsumerIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)

	refusal := rig.refusedSubscribe(t, `{"session_id":"ses_no_ask","self_subscribed":true,"topics":[],"delivery":{"consumer":false,"epoch":"e"}}`)

	refusal.requireRefused(t, http.StatusConflict, "not_requested")
	rig.requireNothingWritten(t, "ses_no_ask")
}

func TestVersionAtLeastComparesEachPartAsANumber(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		version string
		floor   string
		want    bool
	}{
		{version: "14.10.0", floor: "14.9.0", want: true},
		{version: "16.10.0", floor: "16.6.0", want: true},
		{version: "9.0.0", floor: "16.6.0", want: false},
		{version: "14.1.0-rc.1", floor: "14.1.0", want: true},
		{version: "14.0.9", floor: "14.1.0", want: false},
		{version: "source", floor: "14.1.0", want: false},
		{version: "14.1", floor: "14.1.0", want: false},
	} {
		t.Run(c.version+" against "+c.floor, func(t *testing.T) {
			if got := versionAtLeast(c.version, c.floor); got != c.want {
				t.Fatalf("versionAtLeast(%q, %q) = %t, want %t", c.version, c.floor, got, c.want)
			}
		})
	}
}

func TestSessionConsumerRefusalSaysWhatTheClientMustDo(t *testing.T) {
	t.Parallel()
	const (
		update = "update @sjawhar/pi-envoy to 14.1.0 or later"
		field  = "update this client to a build that sends that field"
	)
	for _, c := range []struct {
		name      string
		sessionID string
		client    string
		want      []string
		unwanted  string
	}{
		{
			name:      "a pi-envoy older than consumer delivery",
			sessionID: "ses_old_plugin",
			client:    `"plugin":"@sjawhar/pi-envoy","plugin_version":"14.0.0"`,
			want:      []string{update, "@sjawhar/pi-envoy 14.0.0"},
			unwanted:  field,
		},
		{
			name:      "a released pi-envoy whose major sorts above the floor as text",
			sessionID: "ses_text_sorted_plugin",
			client:    `"plugin":"@sjawhar/pi-envoy","plugin_version":"8.14.1"`,
			want:      []string{update, "@sjawhar/pi-envoy 8.14.1"},
			unwanted:  field,
		},
		{
			name:      "a pi-envoy whose build is no version at all",
			sessionID: "ses_unparsed_plugin",
			client:    `"plugin":"@sjawhar/pi-envoy","plugin_version":"source"`,
			want:      []string{update, "@sjawhar/pi-envoy source"},
			unwanted:  field,
		},
		{
			name:      "a client naming a package and no version",
			sessionID: "ses_no_version",
			client:    `"plugin":"@sjawhar/pi-envoy"`,
			want:      []string{update, "@sjawhar/pi-envoy, which names no version"},
			unwanted:  field,
		},
		{
			name:      "another plugin at a bundle commit",
			sessionID: "ses_other_plugin",
			client:    `"plugin":"@sjawhar/claude-envoy","plugin_version":"68de3e90c155"`,
			want:      []string{field, "@sjawhar/claude-envoy 68de3e90c155", "an Oh My Pi session needs @sjawhar/pi-envoy 14.1.0 or later"},
			unwanted:  update,
		},
		{
			name:      "a client naming a version and no package",
			sessionID: "ses_no_package",
			client:    `"plugin_version":"16.5.0"`,
			want:      []string{field, "a client naming version 16.5.0 and no package"},
			unwanted:  update,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newSessionConsumerRig(t)

			refusal := rig.refusedSubscribe(t, `{"session_id":"`+c.sessionID+`","self_subscribed":true,"topics":[],`+c.client+`}`)

			refusal.requireRefused(t, http.StatusConflict, "not_requested")
			for _, want := range c.want {
				if !strings.Contains(refusal.Error, want) {
					t.Fatalf("refusal %q names no %q", refusal.Error, want)
				}
			}
			if strings.Contains(refusal.Error, c.unwanted) {
				t.Fatalf("refusal %q names %q, which is another client's remedy", refusal.Error, c.unwanted)
			}
			rig.requireNothingWritten(t, c.sessionID)
		})
	}
}

func TestSessionConsumerUnsubscribeShrinksTheFilter(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_shrink"
	rig.subscribe(t, `{"session_id":"ses_shrink","self_subscribed":true,
		"topics":["notifications.dispatch.issue.A.>","notifications.dispatch.issue.B.>"],"delivery":{"consumer":true,"epoch":"e"}}`)

	rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"ses_shrink","topics":["notifications.dispatch.issue.B.>"]}`)

	want := []string{
		"notifications.agent.*." + sessionID, "notifications.agent." + sessionID, "notifications.dispatch.agent.*." + sessionID,
		"notifications.dispatch.issue.A.>", "notifications.envoy.brokerwake." + sessionID, "notifications.envoy.notice.*." + sessionID,
		"notifications.github._._.merge_state." + sessionID + ".>",
	}
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("consumer filters after the unsubscribe %v, want %v", got, want)
	}
}

func TestSessionConsumerRoleClaimKeepsConsumerDelivery(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	rig.subscribe(t, `{"session_id":"ses_claimant","topics":[],"delivery":{"consumer":true,"epoch":"epoch-7"}}`)

	rig.post(t, "/v1/roles/set", `{"session_id":"ses_claimant","role":"session-consumer-claim"}`)

	entry := rig.entry(t, "ses_claimant")
	if entry.Delivery != session.DeliveryConsumer || entry.Epoch != "epoch-7" || !entry.SelfSubscribed || entry.MachineID != "test-machine" {
		t.Fatalf("session entry after the role claim %+v, want consumer delivery at epoch-7, self-subscribed, on test-machine", entry)
	}
}

func TestARoleClaimOverAMissingRecordHoldsAMessageUntilTheHeartbeat(t *testing.T) {
	t.Parallel()
	roleClaimOverMissingRecord(t, false)
}

func TestARoleClaimOverAMissingRecordReturnsAnUnacknowledgedEarlierFrame(t *testing.T) {
	t.Parallel()
	roleClaimOverMissingRecord(t, true)
}

func roleClaimOverMissingRecord(t *testing.T, holdFirst bool) {
	rig := newRelayRigPatient(t)
	const sessionID = "ses_claim_over_missing"
	agent := contracts.LegacyAgentSubject(sessionID)
	answer := answerDone
	if holdFirst {
		first := true
		answer = func(frame relayedFrame) []string {
			if first {
				first = false
				return []string{bus.RelayReplyReceived}
			}
			return answerDone(frame)
		}
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, answer)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 5*time.Second), first)
	if holdFirst {
		awaitAckState(t, rig.consumers, sessionID, 1, 0)
	} else {
		awaitAcked(t, rig.consumers, sessionID, firstSeq)
	}

	if err := rig.harness.client.JS().PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, sessionID)}); err != nil {
		t.Fatalf("remove the record of %s from the bucket: %v", sessionID, err)
	}
	if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("precondition: the cache reads %s as %+v, want the registration on consumer delivery", sessionID, entry)
	}

	rig.post(t, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"claim-over-missing"}`)
	waitFor(t, "the cache to read the claim's bare record of "+sessionID, func() bool {
		entry, err := rig.harness.sessions.Get(sessionID)
		return err == nil && entry.Delivery == ""
	})
	bare := rig.entry(t, sessionID)
	if bare.MachineID != "test-machine" || !bare.SelfSubscribed || bare.Epoch != "" || bare.ConsumerStart != 0 || bare.Title != "" {
		t.Fatalf("the claim over the missing record wrote %+v, want test-machine, self-subscribed and no delivery set", bare)
	}
	stopped, _ := relayHandOverLines(relayCancelNotOurs)
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		return len(linesIn(rig.harness.logs.String(), stopped, map[string]any{"session_id": sessionID, "reason": relayCancelNotOurs.String()})) > 0
	}) {
		t.Errorf("the relay of %s did not stop for the bare record within 5 s", sessionID)
	}

	sent, _ := rig.storeEvent(t, agent)
	standIn.none(t, time.Second)
	if holdFirst {
		rig.awaitHeld(t, sessionID, 2)
	} else {
		rig.awaitPending(t, sessionID, 1)
	}

	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"epoch-1","resume":{"stream_id":"`+rig.streamID(t)+`","seq":`+jsonUint(firstSeq)+`}}}`)
	if entry := rig.entry(t, sessionID); entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("the heartbeat left the record %+v, want consumer delivery", entry)
	}
	if holdFirst {
		requireFrames(t, standIn.collect(t, 2, 5*time.Second), first, sent)
	} else {
		requireFrames(t, standIn.collect(t, 1, 5*time.Second), sent)
	}
	standIn.none(t, time.Second)
}

type recordingRelay struct {
	mu    sync.Mutex
	calls []string
}

func (r *recordingRelay) registered(sessionID string, epochChanged bool, _ uint64, _ relayConsumerFloor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	call := sessionID + " same epoch"
	if epochChanged {
		call = sessionID + " new epoch"
	}
	r.calls = append(r.calls, call)
}

func (r *recordingRelay) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func TestSessionConsumerRegistrationTellsTheRelayWhenTheEpochChanges(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	relay := &recordingRelay{}
	rig.deps.consumers.relay = relay
	body := func(epoch string) string {
		return `{"session_id":"ses_epoch","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"` + epoch + `"}}`
	}

	rig.subscribe(t, body("first"))
	rig.subscribe(t, body("first"))
	rig.subscribe(t, body("second"))
	rig.refusedSubscribe(t, `{"session_id":"ses_epoch_refused","self_subscribed":true,"topics":[]}`)

	want := []string{"ses_epoch new epoch", "ses_epoch same epoch", "ses_epoch new epoch"}
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if !slices.Equal(relay.calls, want) {
		t.Fatalf("relay heard %v, want %v", relay.calls, want)
	}
}

func TestAHubRoleClaimSendsNoRelayResume(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	relay := &recordingRelay{}
	rig.deps.consumers.relay = relay
	const sessionID = "ses_hub_claim"
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"first"}}`)
	relay.mu.Lock()
	relay.calls = nil
	relay.mu.Unlock()
	rig.post(t, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"hub-claim-role"}`)
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if len(relay.calls) != 0 {
		t.Fatalf("a hub role claim told the relay %v, want nothing (the resume is gated to the edge)", relay.calls)
	}
}

func lockUsers(locks *sessionLocks, sessionID string) int {
	locks.mu.Lock()
	defer locks.mu.Unlock()
	if held := locks.locks[sessionID]; held != nil {
		return held.users
	}
	return 0
}

func awaitLockUsers(t *testing.T, locks *sessionLocks, sessionID string, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d callers to hold or wait for the consumer lock of %s", n, sessionID), func() (int, bool) {
		users := lockUsers(locks, sessionID)
		return users, users == n
	})
}

func followWhileLocked(t *testing.T, rig *sessionConsumerRig, sessionID, topic string) {
	t.Helper()
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
		t.Fatalf("store %s's interest in %s: %v", sessionID, topic, err)
	}
	if err := rig.deps.consumers.consumers.UpdateFilter(context.Background(), sessionID, sessionConsumerFilter(sessionID, []string{topic})); err != nil {
		t.Fatalf("set the filter of %s's consumer: %v", sessionID, err)
	}
}

func requireFilters(t *testing.T, rig *sessionConsumerRig, sessionID string, topics ...string) {
	t.Helper()
	want := bus.SessionConsumerFilters(bus.SessionOwnSubjects(sessionID), topics)
	if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
		t.Fatalf("the consumer of %s filters on %v, want %v: the stored topics as they stood when its filter was last written", sessionID, got, want)
	}
}

func postAsync(rig *sessionConsumerRig, path, body string) <-chan int {
	status := make(chan int, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		status <- recorder.Code
	}()
	return status
}

func TestSessionConsumerRegistrationWritesTheTopicsStoredWhenItHoldsTheLock(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_register_stale"
	const followed = "notifications.dispatch.issue.REGISTERSTALE.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	freezeRegistrationBudgets(rig.deps)

	unlock := sync.OnceFunc(rig.deps.consumers.locks.lock(sessionID))
	defer unlock()
	answered := postAsync(rig, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 2)
	followWhileLocked(t, rig, sessionID, followed)
	unlock()
	if status := testwait.Receive(t, "the registration waiting for the consumer lock to answer", answered); status != http.StatusOK {
		t.Fatalf("the registration answered %d, want 200", status)
	}

	requireFilters(t, rig, sessionID, followed)
}

func TestSessionConsumerUnsubscribeWritesTheTopicsStoredWhenItHoldsTheLock(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_refollow_stale"
	const dropped = "notifications.dispatch.issue.REFOLLOWDROPPED.>"
	const followed = "notifications.dispatch.issue.REFOLLOWSTALE.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", dropped))
	freezeRegistrationBudgets(rig.deps)

	unlock := sync.OnceFunc(rig.deps.consumers.locks.lock(sessionID))
	defer unlock()
	answered := postAsync(rig, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 2)
	followWhileLocked(t, rig, sessionID, followed)
	unlock()
	if status := testwait.Receive(t, "the unsubscribe waiting for the consumer lock to answer", answered); status != http.StatusOK {
		t.Fatalf("the unsubscribe answered %d, want 200", status)
	}

	requireFilters(t, rig, sessionID, followed)
}

func TestSessionConsumerRegistrationHoldsTheLockFromItsFilterToItsRow(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	const sessionID = "ses_register_row_lock"
	const followed = "notifications.dispatch.issue.ROWLOCK.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	freezeRegistrationBudgets(rig.deps)

	restarted := make(chan struct{})
	started := false
	rig.deps.consumers.afterRegisterFilter = func() {
		if started {
			return
		}
		started = true
		go func() {
			defer close(restarted)
			if _, pull, _ := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID}); pull != nil {
				pull.Stop()
			}
		}()
		awaitLockWaitOrDone(t, &rig.deps.consumers.locks, sessionID, restarted, "the relay restart")
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	rig.deps.consumers.afterRegisterFilter = nil
	testwait.Receive(t, "the relay restart to finish", restarted)

	requireFilters(t, rig.sessionConsumerRig, sessionID, followed)
	rig.store(t, "notifications.dispatch.issue.ROWLOCK.comment")
	rig.awaitHeld(t, sessionID, 1)
}

func deliveredMetrics(t *testing.T, harness listenerDeliveryHarness) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	harness.metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

func TestSessionConsumerMessageRaisesNoExceptionOnTheDurablePath(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")
	if err := rig.harness.sessions.Put("ses_core_only", session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
		t.Fatalf("write the entry of a session the previous build left on the core path: %v", err)
	}
	rig.harness.handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject("ses_core_only"), "core-only"))})

	rig.subscribe(t, `{"session_id":"ses_relayed","topics":["notifications.dispatch.issue.R.>"],"delivery":{"consumer":true,"epoch":"e"}}`)
	rig.harness.handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, listenerTestEnvelope(contracts.LegacyAgentSubject("ses_relayed"), "relayed-agent"))})
	rig.harness.handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, listenerTestEnvelope("notifications.dispatch.issue.R.comment", "relayed-topic"))})

	if got := exceptionFramesThroughMarker(t, rig.harness.client, exceptions, "notifications.dispatch.issue.R.control"); len(got) != 0 {
		t.Fatalf("the handler raised %d exceptions for consumer-delivery messages, want none: %+v", len(got), got)
	}
	if body := deliveredMetrics(t, rig.harness); !strings.Contains(body, `test_messages_delivered{delivery_status="skipped"} 3`) {
		t.Fatalf("delivery metrics %s, want three skipped", body)
	}
}

func listenerGrantBeforeSessionConsumers() []string {
	durable := bus.ListenerDurable("test-machine")
	allow := []string{
		bus.NotificationTopicPrefix + ">",
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.STREAM.CREATE." + bus.Stream,
		"$JS.API.STREAM.UPDATE." + bus.Stream,
		"$JS.API.STREAM.MSG.GET." + bus.Stream,
		"$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + durable,
		"$JS.ACK." + bus.Stream + "." + durable + ".>",
		"$JS.API.INFO",
	}
	for _, bucket := range []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.CIStateBucket, bus.MergeStateBucket} {
		allow = append(allow, bucketGrant(bucket)...)
	}
	allow = append(allow, natsgrant.ListenerState("test-machine")...)
	allow = append(allow, natsgrant.LastSeen()...)
	return append(allow, "$JS.API.STREAM.PURGE.KV_"+bus.InterestBucket, "$JS.API.STREAM.PURGE.KV_"+bus.MergeStateBucket)
}

func TestSessionConsumerWithoutTheGrantIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, listenerGrantBeforeSessionConsumers()...)
	credentials := []bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed))}
	client, err := bus.ConnectOwningStream([]string{grant.URL}, bus.WithReplicas(1), credentials[0])
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigWithConnections(t, client, grant.URL, grant.URL, credentials, credentials)

	first := rig.refusedSubscribe(t, `{"session_id":"ses_ungranted","self_subscribed":true,"topics":["notifications.dispatch.issue.U.>"],"delivery":{"consumer":true,"epoch":"e"}}`)
	second := rig.refusedSubscribe(t, `{"session_id":"ses_ungranted_too","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"e"}}`)

	for _, refusal := range []subscribeRefusal{first, second} {
		refusal.requireRefused(t, http.StatusServiceUnavailable, "no_grant")
	}
	if lines := strings.Count(rig.harness.logs.String(), "every registration is refused until the grant carries them"); lines != 1 {
		t.Fatalf("the missing grant was logged %d times, want once:\n%s", lines, rig.harness.logs.String())
	}
	if rig.deps.consumers.deleteConsumer(context.Background(), rig.deps, "ses_ungranted_gone", nil) {
		t.Fatal("the delete of ses_ungranted_gone's consumer reported the consumer gone; this user may make no session consumer call at all")
	}
	if lines := strings.Count(rig.harness.logs.String(), "every registration is refused until the grant carries them"); lines != 1 {
		t.Fatalf("the missing grant was logged %d times once a delete had met it too, want once:\n%s", lines, rig.harness.logs.String())
	}
	if lines := strings.Count(rig.harness.logs.String(), "session consumer delete failed"); lines != 0 {
		t.Fatalf("the delete wrote %d failure lines of its own, want none: the episode's one warning is the whole of it\n%s", lines, rig.harness.logs.String())
	}
	rig.requireNothingWritten(t, "ses_ungranted")
	rig.requireNothingWritten(t, "ses_ungranted_too")
}

func cappedNotificationStream(t *testing.T, uri string, limit int) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream to create the capped stream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name:         bus.Stream,
		Subjects:     bus.StreamCarriedSubjects(),
		Retention:    natsgo.LimitsPolicy,
		Discard:      natsgo.DiscardNew,
		Storage:      natsgo.FileStorage,
		MaxConsumers: limit,
		Metadata:     map[string]string{bus.StreamIDMetadataKey: id.New()},
	}); err != nil {
		t.Fatalf("create %s holding at most %d consumers: %v", bus.Stream, limit, err)
	}
}

func fillConsumerLimit(t *testing.T, client *bus.Client, limit int) {
	t.Helper()
	js := client.JS()
	for filler := 0; ; filler++ {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read %s: %v", bus.Stream, err)
		}
		if info.State.Consumers >= limit {
			return
		}
		name := fmt.Sprintf("filler-%d", filler)
		if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
			t.Fatalf("create the consumer %s that fills the stream to its cap: %v", name, err)
		}
	}
}

func TestSessionConsumerAtTheStreamsConsumerLimitIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	const limit = 8
	url := testnats.URL(t)
	cappedNotificationStream(t, url, limit)
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigOn(t, client, url)
	const held = `{"session_id":"ses_under_cap","self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"e"}}`
	rig.subscribe(t, held)
	fillConsumerLimit(t, client, limit)

	refusal := rig.refusedSubscribe(t, `{"session_id":"ses_capped","self_subscribed":true,"topics":["notifications.dispatch.issue.CAP.>"],"delivery":{"consumer":true,"epoch":"e"}}`)

	refusal.requireRefused(t, http.StatusServiceUnavailable, "consumer_limit")
	for _, named := range []string{bus.Stream, "max_consumers", "ses_capped"} {
		if !strings.Contains(refusal.Error, named) {
			t.Fatalf("the refusal %q does not name %s", refusal.Error, named)
		}
	}
	if _, err := rig.consumers.Info(context.Background(), "ses_capped"); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("consumer of ses_capped: %v, want none", err)
	}
	rig.requireNothingWritten(t, "ses_capped")
	if answer := rig.subscribe(t, held); answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration of ses_under_cap, whose consumer the stream holds, was answered %s, want consumer delivery", answer.raw)
	}
}

func TestSessionConsumerPortlessSessionIsDeliveredByItsRelayAlone(t *testing.T) {
	t.Parallel()
	rig := newRelayRigReceipt(t, relayPauseFirst, relayPauseMax, math.MaxInt64)
	sessionID := "ses_portless_" + id.New()
	agentSubject := contracts.LegacyAgentSubject(sessionID)
	topic := "notifications.dispatch.issue.PORTLESS-" + id.New() + ".comment"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+">")
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	durable := "listener-portless-" + id.New()
	bindTestDurable(t, rig, durable, agentSubject)

	agent, agentSeq := rig.storeEvent(t, agentSubject)
	followed, _ := rig.storeEvent(t, topic)
	rig.harness.handler(&natsgo.Msg{Subject: topic, Data: marshalListenerEnvelope(t, followed)})

	requireFrames(t, standIn.receive(t, 2), agent, followed)
	awaitSkipped(t, rig.harness, 2)
	awaitFanoutFinished(t, rig, durable, agentSeq)
	if got := exceptionFramesThroughMarker(t, rig.harness.client, exceptions, topic); len(got) != 0 {
		t.Fatalf("the durable path raised %d exceptions for a relayed session, want none: %+v", len(got), got)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

func awaitSkipped(t *testing.T, harness listenerDeliveryHarness, want int) {
	t.Helper()
	line := fmt.Sprintf(`test_messages_delivered{delivery_status="skipped"} %d`, want)
	testwait.Until(t, "delivery metrics to contain "+line, func() (string, bool) {
		body := deliveredMetrics(t, harness)
		return body, strings.Contains(body, line)
	})
}

// If this test fails because it is brittle, delete it.
func TestTheListenerDerivesItsInactiveThresholdFromItsOwnWindows(t *testing.T) {
	t.Parallel()
	const (
		bucketAge = 2 * time.Hour
		horizon   = time.Minute
	)
	rig := newSessionConsumerRig(t,
		session.WithSessionTTL(bucketAge),
		session.WithSessionLiveWindow(horizon),
		session.WithSessionGoneHorizon(horizon),
	)
	if ttl := rig.harness.sessions.TTL(); ttl != bucketAge {
		t.Fatalf("the rig's session bucket keeps a record for %s, want %s: this row needs an age above its gone horizon", ttl, bucketAge)
	}

	threshold := inactiveThresholdFor(rig.harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval)

	if bound := bucketAge + defaultSessionReapInterval + defaultSessionConsumerSweepInterval; threshold <= bound {
		t.Fatalf("the inactive threshold is %s, want it above this deployment's sweep bound %s: a record kept %s, the reaper's pass %s, the sweep's pass %s",
			threshold, bound, bucketAge, defaultSessionReapInterval, defaultSessionConsumerSweepInterval)
	}
	const sessionID = "ses_inactive_threshold"
	rig.subscribe(t, `{"session_id":"`+sessionID+`","self_subscribed":true,"topics":[],
		"delivery":{"consumer":true,"epoch":"e"}}`)
	info, err := rig.consumers.Info(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.Config.InactiveThreshold != threshold {
		t.Fatalf("the consumer of %s carries an inactive threshold of %s, want the %s this listener's windows derive", sessionID, info.Config.InactiveThreshold, threshold)
	}
}

type heldCreates struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	creates atomic.Int32
}

func (h *heldCreates) let() { h.once.Do(func() { close(h.release) }) }

func holdCreates(t *testing.T, rig *sessionConsumerRig, sessionID string, fail error) *heldCreates {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	held := &heldCreates{entered: make(chan struct{}, 8), release: make(chan struct{})}
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(consumer string) error {
		if consumer != name {
			return nil
		}
		held.entered <- struct{}{}
		if held.creates.Add(1) > 1 {
			return nil
		}
		<-held.release
		return fail
	})
	t.Cleanup(func() {
		held.let()
		consumers.SetCreateFault(nil)
	})
	return held
}

func heldCreateRig(t *testing.T, sessionOptions ...session.SessionRegistryOption) (*sessionConsumerRig, *clocktest.Fake, *recordingRelay, time.Time) {
	t.Helper()
	rig := newSessionConsumerRig(t, sessionOptions...)
	clock := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = clock, clock
	relay := &recordingRelay{}
	rig.deps.consumers.relay = relay
	return rig, clock, relay, clock.Now()
}

func (rig *sessionConsumerRig) subscribeBeforeItsCreateFails(t *testing.T, sessionID, body string) subscribeAnswer {
	t.Helper()
	clock := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = clock, clock
	landed := make(chan string, 1)
	rig.deps.consumers.afterLand = func(id string) { landed <- id }
	held := holdCreates(t, rig, sessionID, errors.New("the hub lost the create in this test"))
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig, body, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	grace := clock.Now().Add(consumerCreateGrace)
	clock.AwaitArmedAt(t, "the registration's grace for its create", grace)
	clock.Set(grace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	held.let()
	testwait.Receive(t, "the landing of the create that failed", landed)
	return answer
}

func registerInBackground(rig *sessionConsumerRig, sessionID string, answers chan<- *httptest.ResponseRecorder) {
	subscribeInBackground(rig, consumerRegistration(sessionID, "epoch-1"), answers)
}

func subscribeInBackground(rig *sessionConsumerRig, body string, answers chan<- *httptest.ResponseRecorder) {
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", body))
		answers <- recorder
	}()
}

func decodeSubscribed(t *testing.T, what string, recorder *httptest.ResponseRecorder) subscribeAnswer {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s; want 200", what, recorder.Code, recorder.Body.String())
	}
	answer := subscribeAnswer{raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Delivery == nil || answer.Delivery.Gap == nil {
		t.Fatalf("%s answered %s (%v); want a consumer delivery with its gap", what, answer.raw, err)
	}
	return answer
}

func TestARegistrationWhoseConsumerCreateIsHeldAnswersItsFixedStartAndSendsOneCreate(t *testing.T) {
	t.Parallel()
	rig, clock, relay, start := heldCreateRig(t)
	const sessionID = "ses_create_held"
	first := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 2)
	registerInBackground(rig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	if answer.Delivery.ConsumerStart != first || *answer.Delivery.Gap {
		t.Fatalf("the registration whose create is held answered %s; want consumer_start %d and no gap", answer.raw, first)
	}
	if calls := relay.snapshot(); len(calls) != 0 {
		t.Fatalf("the relay heard %v before the create landed; want nothing", calls)
	}
	registerInBackground(rig, sessionID, answers)
	second := decodeSubscribed(t, "the second registration while the create is held", testwait.Receive(t, "the second registration's answer while the create is held", answers))
	if second.Delivery.ConsumerStart != first || *second.Delivery.Gap {
		t.Fatalf("the second registration answered %s; want the held create's consumer_start %d and no gap", second.raw, first)
	}
	rig.store(t, contracts.LegacyAgentSubject(sessionID))
	held.let()
	testwait.Until(t, "the create's landing to tell the relay", func() (string, bool) {
		calls := relay.snapshot()
		return fmt.Sprint(calls), slices.Contains(calls, sessionID+" new epoch")
	})
	if got := held.creates.Load(); got != 1 {
		t.Fatalf("the hub was sent %d creates of the consumer of %s; want one", got, sessionID)
	}
	if got := rig.startSeq(t, sessionID); got != first {
		t.Fatalf("the consumer of %s starts at %d; want %d, the start its registrations answered", sessionID, got, first)
	}
	rig.awaitPending(t, sessionID, 2)
}

type createToldTwice struct {
	*sessionConsumerRig
	held          *heldCreates
	landed        chan string
	streamID      string
	first, second uint64
}

func holdCreateAtSecond(t *testing.T, sessionID string, cause error) *createToldTwice {
	t.Helper()
	rig, clock, _, start := heldCreateRig(t)
	c := &createToldTwice{sessionConsumerRig: rig, landed: make(chan string, 1), streamID: rig.streamID(t)}
	rig.deps.consumers.afterLand = func(id string) { c.landed <- id }
	c.first = rig.store(t, contracts.LegacyAgentSubject(sessionID))
	c.second = rig.store(t, contracts.LegacyAgentSubject(sessionID))
	c.held = holdCreates(t, rig, sessionID, cause)
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig, consumerResumeRegistration(sessionID, "epoch-1", c.streamID, c.first), answers)
	testwait.Receive(t, "the registration's create to reach the hub", c.held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	told := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	if told.Delivery.ConsumerStart != c.second {
		t.Fatalf("control: the registration whose create is held was told the start %d, want %d", told.Delivery.ConsumerStart, c.second)
	}
	return c
}

func TestARegistrationRefusedDuringACreateMovesTheStartOfNoLaterOne(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refused_during_create"
	c := holdCreateAtSecond(t, sessionID, nil)
	var refused listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(consumerResumeRegistration(sessionID, "epoch-2", c.streamID, c.first-1)), &refused); err != nil {
		t.Fatal(err)
	}
	outcome, refusal, release := c.deps.consumers.consumerFor(testwait.Context(t), c.deps, refused, nil, false, nil)
	release()
	if refusal != nil || outcome.consumerStart != c.first {
		t.Fatalf("control: the registration whose write is refused afterwards had the start %d, refused %v; want %d", outcome.consumerStart, refusal, c.first)
	}
	next := c.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if start := next.Delivery.ConsumerStart; start != c.second {
		t.Errorf("the registration after a refused one was told the start %d, want %d, the only start that the session was told", start, c.second)
	}
}

func TestTheFailureOfACreateNamesTheEarlierStartThatWasToldMeanwhile(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_earlier_told_during_create"
	cause := errors.New("the hub lost the create in this test")
	c := holdCreateAtSecond(t, sessionID, cause)
	earlier := c.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", c.streamID, c.first-1))
	if start := earlier.Delivery.ConsumerStart; start != c.first {
		t.Fatalf("control: the registration that asks for an earlier start than the create's was told %d, want %d", start, c.first)
	}
	c.held.let()
	testwait.Receive(t, "the failed create's landing to return", c.landed)

	again := c.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	if start := again.Delivery.ConsumerStart; start != c.first {
		t.Errorf("the registration after the failed create was told the start %d, want %d", start, c.first)
	}
	requireAnsweredCreateFailureWarning(t, "the registration after the failed create", again.Warnings, sessionID, cause.Error(), c.first)
}

func TestACreateThatFailedAfterItsAnswerIsMadeAgainAtTheAnsweredStartAndShowsTheGap(t *testing.T) {
	t.Parallel()
	rig, clock, _, start := heldCreateRig(t)
	const sessionID = "ses_create_failed"
	landed := make(chan string, 1)
	rig.deps.consumers.afterLand = func(id string) { landed <- id }
	first := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	second := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	cause := errors.New("the hub lost the create in this test")
	held := holdCreates(t, rig, sessionID, cause)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	if answer.Delivery.ConsumerStart != first || *answer.Delivery.Gap {
		t.Fatalf("the registration answered %s; want consumer_start %d and no gap", answer.raw, first)
	}
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: second}); err != nil {
		t.Fatalf("purge the stream below %d: %v", second, err)
	}
	held.let()
	if got := testwait.Receive(t, "the failed detached landing to return", landed); got != sessionID {
		t.Fatalf("landing returned for %s, want %s", got, sessionID)
	}
	again := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if again.Delivery == nil || again.Delivery.ConsumerStart != first || again.Delivery.Gap == nil || !*again.Delivery.Gap {
		t.Fatalf("the next registration answered %s; want consumer_start %d with the gap of the start that aged out", again.raw, first)
	}
	requireAnsweredCreateFailureWarning(t, "the registration recreating the consumer", again.Warnings, sessionID, cause.Error(), first)
	if got := rig.startSeq(t, sessionID); got != first {
		t.Fatalf("the consumer of %s starts at %d; want %d, the start both registrations answered", sessionID, got, first)
	}
	if got := held.creates.Load(); got != 2 {
		t.Fatalf("the hub was sent %d creates of the consumer of %s; want the failed one and the next registration's", got, sessionID)
	}
	clean := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if clean.Delivery == nil || clean.Delivery.ConsumerStart != first || clean.Delivery.Gap == nil || *clean.Delivery.Gap {
		t.Fatalf("the subsequent clean registration answered %s; want consumer_start %d with no new gap", clean.raw, first)
	}
	if len(clean.Warnings) != 0 {
		t.Fatalf("the subsequent clean registration warned %q; want no repeated create failure", clean.Warnings)
	}
	if got := rig.startSeq(t, sessionID); got != first {
		t.Fatalf("the clean registration moved the consumer start to %d; want %d", got, first)
	}
	if got := held.creates.Load(); got != 2 {
		t.Fatalf("the clean registration sent another create: got %d creates, want the failed one and its recreation", got)
	}
}

func TestASessionThatAsksForAnEarlierStartWhileItsCreateIsInFlightGetsIt(t *testing.T) {
	t.Parallel()
	lostCreate := errors.New("the hub lost the create in this test")
	for _, row := range []struct {
		name, sessionID string
		fail            error
		unread          bool
	}{
		{name: "its create lands", sessionID: "ses_earlier_landed"},
		{name: "its create fails", sessionID: "ses_earlier_failed", fail: lostCreate},
		{name: "its create lands and the repair cannot read the consumer", sessionID: "ses_earlier_unread", unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, clock, _, start := heldCreateRig(t)
			sessionID, delivery, streamID := row.sessionID, rig.deps.consumers, rig.streamID(t)
			landed := make(chan string, 1)
			delivery.afterLand = func(id string) { landed <- id }
			delivery.beforeRepairPlan = func() {
				if row.unread {
					delivery.consumers.SetInfoFault(func(string) error { return errors.New("the consumer read faulted") })
					return
				}
				awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			}
			rig.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			asked := rig.store(t, contracts.LegacyAgentSubject(sessionID))
			later := rig.store(t, contracts.LegacyAgentSubject(sessionID))
			held := holdCreates(t, rig, sessionID, row.fail)
			answers := make(chan *httptest.ResponseRecorder, 1)
			subscribeInBackground(rig, consumerResumeRegistration(sessionID, "epoch-1", streamID, asked), answers)
			testwait.Receive(t, "the registration's create to reach the hub", held.entered)
			clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
			clock.Advance(consumerCreateGrace)
			first := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
			requireLateCreateAnswer(t, first, sessionID, streamID, later)

			again := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, asked-1))
			requireLateCreateAnswer(t, again, sessionID, streamID, asked)
			held.let()
			testwait.Receive(t, "the create's landing to return", landed)
			delivery.beforeRepairPlan = nil
			delivery.consumers.SetInfoFault(nil)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			if row.unread || row.fail != nil {
				rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
			}
			if got := rig.entry(t, sessionID).ConsumerStart; got != asked {
				t.Errorf("the record of %s names the start %d, want %d", sessionID, got, asked)
			}
			if got := rig.startSeq(t, sessionID); got != asked {
				t.Fatalf("the consumer of %s starts at %d, want %d, the start that the session asked for when it returned", sessionID, got, asked)
			}
			rig.awaitPending(t, sessionID, 2)
		})
	}
}

func TestAnEarlierStartToldWhileACreateIsInFlightOutlivesTheCreate(t *testing.T) {
	t.Parallel()
	rig, clock, _, start := heldCreateRig(t)
	const sessionID = "ses_earlier_before_the_landing"
	delivery, streamID := rig.deps.consumers, rig.streamID(t)
	landed := make(chan string, 1)
	delivery.afterLand = func(id string) { landed <- id }
	rig.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	asked, later := rig.store(t, contracts.LegacyAgentSubject(sessionID)), rig.store(t, contracts.LegacyAgentSubject(sessionID))
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig, consumerResumeRegistration(sessionID, "epoch-1", streamID, asked), answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	first := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	requireLateCreateAnswer(t, first, sessionID, streamID, later)
	again := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, asked-1))
	requireLateCreateAnswer(t, again, sessionID, streamID, asked)

	reached, proceed := make(chan struct{}), make(chan struct{})
	delivery.beforeRegister = sync.OnceFunc(func() {
		close(reached)
		<-proceed
	})
	subscribeInBackground(rig, consumerRegistration(sessionID, "epoch-2"), answers)
	testwait.Receive(t, "the next registration to reach its consumer call", reached)
	unlock := delivery.locks.lock(sessionID)
	close(proceed)
	awaitLockUsers(t, &delivery.locks, sessionID, 2)
	held.let()
	awaitLockUsers(t, &delivery.locks, sessionID, 3)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	if made := rig.startSeq(t, sessionID); made != later {
		t.Fatalf("control: the create that was in flight made the consumer of %s at %d, want %d", sessionID, made, later)
	}
	unlock()

	next := decodeSubscribed(t, "the registration before the landing", testwait.Receive(t, "the answer of the registration before the landing", answers))
	testwait.Receive(t, "the create's landing to return", landed)
	if told := next.Delivery.ConsumerStart; told != asked {
		t.Errorf("the registration of %s before the landing was told the start %d, want %d, as the one before it", sessionID, told, asked)
	}
	if made := rig.startSeq(t, sessionID); made != asked {
		t.Errorf("the consumer of %s starts at %d, want %d, the start that the session was told while the create was in flight", sessionID, made, asked)
	}
}

func TestADeleteDuringAnInFlightCreateLeavesNoConsumerAndNoRelay(t *testing.T) {
	t.Parallel()
	rig, clock, relay, start := heldCreateRig(t)
	const sessionID = "ses_create_deleted"
	landed := make(chan string, 1)
	rig.deps.consumers.afterLand = func(landedID string) { landed <- landedID }
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	rig.deregisterWithoutWaiting(t, sessionID, "")
	testwait.Until(t, "the delete to wait for the create in flight", func() (string, bool) {
		lines := linesIn(rig.harness.logs.String(), "session consumer delete waits for the create of the session's consumer in flight", map[string]any{"session_id": sessionID})
		return fmt.Sprintf("%d lines", len(lines)), len(lines) == 1
	})
	held.let()
	if got := testwait.Receive(t, "the create's landing to return", landed); got != sessionID {
		t.Fatalf("the landing that returned was %s's; want %s's", got, sessionID)
	}
	awaitConsumerDeletes(t, rig.deps.consumers, "the deregistration of "+sessionID+" returns")
	rig.requireNoConsumer(t, sessionID)
	if calls := relay.snapshot(); len(calls) != 0 {
		t.Fatalf("the relay heard %v for a session deleted while its create was in flight; want nothing", calls)
	}
	if creating := rig.deps.consumers.inFlight(sessionID); creating != nil {
		t.Fatalf("the create of %s is still in flight after its landing returned", sessionID)
	}
}
