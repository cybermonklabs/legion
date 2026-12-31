//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const orderSupersededReason = "interest_order_superseded"

func postInterestRequest(t *testing.T, mux *http.ServeMux, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request to %s: %v", path, err)
	}
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(encoded))))
	return recorder
}

func (rig *interestRig) registerAs(t *testing.T, instance string, order uint64, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"session_id": interestSession, "topics": topics, "self_subscribed": true,
		"delivery": map[string]any{"consumer": true, "epoch": "e"}}
	if order > 0 {
		body["interest_order"] = order
	}
	if instance != "" {
		body["client_instance_id"] = instance
	}
	return postInterestRequest(t, rig.mux, "/v1/interests/subscribe", body)
}

func (rig *interestRig) register(t *testing.T, order uint64, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.registerAs(t, "", order, topics...)
}

func (rig *interestRig) unsubscribe(t *testing.T, order uint64, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"session_id": interestSession, "topics": topics}
	if order > 0 {
		body["interest_order"] = order
	}
	return postInterestRequest(t, rig.mux, "/v1/interests/unsubscribe", body)
}

func requireApplied(t *testing.T, recorder *httptest.ResponseRecorder, what string) {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s: status %d, body %s; want 200", what, recorder.Code, recorder.Body.String())
	}
}

func requireOrderSuperseded(t *testing.T, recorder *httptest.ResponseRecorder, what string, stored uint64) {
	t.Helper()
	var refusal struct {
		Reason      string `json:"reason"`
		StoredOrder uint64 `json:"stored_order"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
	if recorder.Code != http.StatusConflict || refusal.Reason != orderSupersededReason || refusal.StoredOrder != stored {
		t.Fatalf("%s: status %d, body %s; want 409 with reason %s naming stored_order %d",
			what, recorder.Code, recorder.Body.String(), orderSupersededReason, stored)
	}
}

func (r *edgeRig) projectsToken(sessionID, name string, projects ...string) string {
	token := "access-token-of-" + sessionID + "-" + name
	answer := sessionAnswer(sessionID, "outside@example.com", r.caller.JKT())
	answer.Projects = projects
	r.broker.Says(token, answer)
	return token
}

func orderedRegistration(t *testing.T, sessionID string, order uint64, topics ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": topics,
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "interest_order": order})
	if err != nil {
		t.Fatalf("encode the registration at order %d: %v", order, err)
	}
	return string(body)
}

func (rig *interestRig) requireTopics(t *testing.T, what string, topics ...string) {
	t.Helper()
	stored, err := rig.deps.registry.Get(testwait.Context(t), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	want := slices.Sorted(slices.Values(append([]string{contracts.LegacyAgentSubject(interestSession)}, topics...)))
	if got := slices.Sorted(slices.Values(stored.Topics)); !slices.Equal(got, want) {
		t.Fatalf("%s: the row holds %v; want %v", what, got, want)
	}
}

func TestARegistrationThatArrivesAfterANewerRegistrationOfItsSessionIsRefused(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.k12-kept", "notifications.team.k12-removed"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 1, kept, removed), "the earlier registration at order 1")
	requireApplied(t, rig.unsubscribe(t, 3, removed), "the unsubscribe of "+removed+" at order 3, sent after the older registration at order 2")
	requireApplied(t, rig.register(t, 4, kept), "the newer registration at order 4")
	requireOrderSuperseded(t, rig.register(t, 2, kept, removed), "the older registration at order 2, whose request reaches the listener last", 4)
	rig.requireTopics(t, "after the older registration", kept)
}

func TestAnOlderRegistrationLandingBetweenAnUnsubscribeAndANewerRegistrationIsRefused(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.order-kept", "notifications.team.order-removed"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 1, kept, removed), "the earlier registration at order 1")
	requireApplied(t, rig.unsubscribe(t, 3, removed), "the unsubscribe of "+removed+" at order 3")
	requireOrderSuperseded(t, rig.register(t, 2, kept, removed), "the older registration at order 2, landing after the unsubscribe", 3)
	requireApplied(t, rig.register(t, 4, kept), "the newer registration at order 4")
	rig.requireTopics(t, "after the newer registration", kept)
}

func restartedInterestSession(t *testing.T, first, second string) *interestRig {
	t.Helper()
	rig := newInterestRig(t)
	requireApplied(t, rig.registerAs(t, "instance-a", 10, first), "instance A's registration at order 10")
	requireApplied(t, rig.registerAs(t, "instance-a", 11, first), "instance A's registration at order 11")
	requireApplied(t, rig.registerAs(t, "instance-b", 20, first, second), "instance B's first registration at order 20")
	rig.requireTopics(t, "after instance B's first registration", first, second)
	return rig
}

func TestANewProcesssFirstRegistrationIsAcceptedAboveTheOldProcesssOrders(t *testing.T) {
	t.Parallel()
	restartedInterestSession(t, "notifications.team.restart-a", "notifications.team.restart-b")
}

func TestALateRegistrationOfTheOldProcessIsRefusedAfterTheNewProcesssFirst(t *testing.T) {
	t.Parallel()
	const a, b, late = "notifications.team.late-a", "notifications.team.late-b", "notifications.team.late-old"
	rig := restartedInterestSession(t, a, b)
	requireOrderSuperseded(t, rig.registerAs(t, "instance-a", 12, a, late), "instance A's late registration at order 12", 20)
	rig.requireTopics(t, "after instance A's late registration", a, b)
}

func TestTheFenceHoldsAfterTheSessionMovesToAnotherListener(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.move-kept", "notifications.team.move-removed"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_move", kept)
	if recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body.with("interest_order", 2)), nil); recorder.Code != http.StatusOK {
		t.Fatalf("the registration at order 2 through the first listener: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	b := c.second(t, causeRigConfig{})
	testwait.Eventually(t, "the second listener's copy to hold the interest row of "+s.id, func() bool {
		_, cached := b.harness.registry.Cached(s.id)
		return cached
	})
	stale := b.send(http.MethodPost, "/v1/interests/subscribe", s.encoded(t, s.body.with("interest_order", 1).with("topics", []string{kept, removed})), nil)
	requireOrderSuperseded(t, stale, "the registration at order 1 through the second listener", 2)
	c.requireRowTopics(t, s, "after the refused registration through the second listener", contracts.LegacyAgentSubject(s.id), kept)
}

func TestARegistrationWithNoOrderIsAppliedAndKeepsTheStoredOrder(t *testing.T) {
	t.Parallel()
	const a, b, c = "notifications.team.unordered-a", "notifications.team.unordered-b", "notifications.team.unordered-c"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 5, a), "the registration at order 5")
	requireApplied(t, rig.register(t, 0, a, b), "the registration with no order")
	rig.requireTopics(t, "after the registration with no order", a, b)
	requireOrderSuperseded(t, rig.register(t, 4, a, c), "the registration at order 4 after the one with no order", 5)
	rig.requireTopics(t, "after the registration at order 4", a, b)
}

func TestAStaleUnsubscribeRemovesNothingAndACurrentOneRemoves(t *testing.T) {
	t.Parallel()
	const a, b = "notifications.team.unsubscribe-a", "notifications.team.unsubscribe-b"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 5, a, b), "the registration at order 5")
	requireOrderSuperseded(t, rig.unsubscribe(t, 4, b), "the unsubscribe of "+b+" at order 4", 5)
	rig.requireTopics(t, "after the stale unsubscribe", a, b)
	requireApplied(t, rig.unsubscribe(t, 6, b), "the unsubscribe of "+b+" at order 6")
	rig.requireTopics(t, "after the current unsubscribe", a)
}

func TestAnUnsubscribeWithNoOrderIsAppliedAndKeepsTheStoredOrder(t *testing.T) {
	t.Parallel()
	const a, b, c = "notifications.team.unordered-unsubscribe-a", "notifications.team.unordered-unsubscribe-b", "notifications.team.unordered-unsubscribe-c"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 5, a, b), "the registration at order 5")
	requireApplied(t, rig.unsubscribe(t, 0, b), "the unsubscribe of "+b+" with no order")
	rig.requireTopics(t, "after the unsubscribe with no order", a)
	requireOrderSuperseded(t, rig.register(t, 4, a, c), "the registration at order 4 after the unsubscribe with no order", 5)
	rig.requireTopics(t, "after the registration at order 4", a)
	requireApplied(t, rig.register(t, 0, a, c), "a second registration with no order")
	rig.requireTopics(t, "after the second registration with no order", a, c)
}

func TestAnInterestOrderAboveTheLargestIntegerEveryJSONReaderHoldsExactlyIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	const kept, added = "notifications.team.bound-kept", "notifications.team.bound-added"
	const largest, above = 1<<53 - 1, 1 << 53
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 1, kept), "the registration at order 1")
	requireOrderOutOfRange(t, rig.register(t, above, kept, added), "the registration at order 2^53")
	requireOrderOutOfRange(t, rig.unsubscribe(t, above, kept), "the unsubscribe of "+kept+" at order 2^53")
	rig.requireTopics(t, "after the calls at order 2^53", kept)
	requireApplied(t, rig.register(t, largest, kept, added), "the registration at order 2^53-1")
	requireApplied(t, rig.unsubscribe(t, largest, added), "the unsubscribe of "+added+" at order 2^53-1")
	rig.requireTopics(t, "after the calls at order 2^53-1", kept)
}

func requireOrderOutOfRange(t *testing.T, recorder *httptest.ResponseRecorder, what string) {
	t.Helper()
	var refusal struct {
		Expected []string `json:"expected"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
	if recorder.Code != http.StatusBadRequest || !slices.Equal(refusal.Expected, []string{"interest_order"}) {
		t.Fatalf("%s: status %d, body %s; want 400 naming interest_order", what, recorder.Code, recorder.Body.String())
	}
}

func TestAStaleUnsubscribeOfARoleLaneFreesNoClaim(t *testing.T) {
	t.Parallel()
	const a = "notifications.team.lane-a"
	for _, tc := range []struct {
		name, role, instance string
		everyTopic           bool
	}{
		{name: "an unsubscribe of the lane that names no process", role: "order-lane-role"},
		{name: "an unsubscribe of every topic that names the claim's process", role: "order-every-topic-role", instance: "instance-a", everyTopic: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lane := contracts.RoleTopicPrefix + tc.role
			rig := newInterestRig(t)
			requireApplied(t, rig.registerAs(t, tc.instance, 5, a), "the registration at order 5")
			claim := map[string]any{"session_id": interestSession, "role": tc.role}
			unsubscribe := map[string]any{"session_id": interestSession, "topics": []string{lane}, "interest_order": 4}
			if tc.everyTopic {
				unsubscribe["topics"] = []string{}
			}
			if tc.instance != "" {
				claim["client_instance_id"] = tc.instance
				unsubscribe["client_instance_id"] = tc.instance
			}
			requireApplied(t, postInterestRequest(t, rig.mux, "/v1/roles/set", claim), "the claim of "+tc.role)
			requireOrderSuperseded(t, postInterestRequest(t, rig.mux, "/v1/interests/unsubscribe", unsubscribe), tc.name+" at order 4", 5)
			if claim := storedRoleClaim(t, rig.deps.registry, tc.role); claim.HolderSessionID != interestSession || claim.HandedBack {
				t.Fatalf("after %s at order 4, %s's claim is held by %q, handed back %t; want it still held by %s and not handed back",
					tc.name, tc.role, claim.HolderSessionID, claim.HandedBack, interestSession)
			}
			rig.requireTopics(t, "after "+tc.name+" at order 4", a, lane)
		})
	}
}

func TestTheFenceHoldsAfterARoleClaimRewritesTheRow(t *testing.T) {
	t.Parallel()
	const a, b, role = "notifications.team.claimed-a", "notifications.team.claimed-b", "order-claimed-role"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 5, a), "the registration at order 5")
	requireApplied(t, postInterestRequest(t, rig.mux, "/v1/roles/set", map[string]any{"session_id": interestSession, "role": role}), "the claim of "+role)
	rig.requireTopics(t, "after the claim of "+role, a, contracts.RoleTopicPrefix+role)
	requireOrderSuperseded(t, rig.register(t, 4, a, b), "the registration at order 4 after the claim's merge", 5)
	rig.requireTopics(t, "after the registration at order 4", a, contracts.RoleTopicPrefix+role)
}

func TestARequestWhoseOrderAloneRoseTakesTheFullPathAndStoresTheLargerOrder(t *testing.T) {
	t.Parallel()
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_heartbeat", "notifications.team.order-heartbeat")
	s.body = s.body.with("interest_order", 10)
	c.keep(t, s)
	s.body = s.body.with("interest_order", 11)
	c.register(t, s, "a heartbeat whose interest_order alone rose", wantFullPath)
	c.register(t, s, "a heartbeat that sends interest_order 11 again", wantUnchangedPath)
	c.registerBody(t, s, s.body.with("interest_order", 10), "a heartbeat at interest_order 10, below the 11 the row stores",
		causeWant{path: causeFull, status: http.StatusConflict, reason: orderSupersededReason})
}

func (r *causeRig) unsubscribeOrdered(t *testing.T, s *causeSession, order uint64, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": s.id, "topics": topics, "interest_order": order})
	if err != nil {
		t.Fatalf("encode the unsubscribe of %s: %v", s.id, err)
	}
	return r.send(http.MethodPost, "/v1/interests/unsubscribe", string(body), nil)
}

func (c *causeCase) requireRowTopics(t *testing.T, s *causeSession, what string, topics ...string) {
	t.Helper()
	stored, err := c.a.harness.registry.Get(testwait.Context(t), s.id)
	if err != nil {
		t.Fatalf("read the stored interest of %s: %v", s.id, err)
	}
	if got, want := slices.Sorted(slices.Values(stored.Topics)), slices.Sorted(slices.Values(topics)); !slices.Equal(got, want) {
		t.Fatalf("%s: the row of %s holds %v; want %v", what, s.id, got, want)
	}
}

func TestAResubscribeAboveTheStoredOrderStoresItSoAnUnsubscribeSentBeforeItIsRefused(t *testing.T) {
	t.Parallel()
	const kept, again = "notifications.team.resubscribe-kept", "notifications.team.resubscribe-again"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_resubscribe", kept, again)
	s.body = s.body.with("interest_order", 4)
	c.keep(t, s)
	s.body = s.body.with("interest_order", 6)
	c.register(t, s, "the subscribe of "+again+" again at order 6, while the row still holds it", wantFullPath)
	requireOrderSuperseded(t, c.a.unsubscribeOrdered(t, s, 5, again), "the unsubscribe of "+again+" at order 5, sent before the subscribe at order 6", 6)
	c.requireRowTopics(t, s, "after the unsubscribe at order 5", contracts.LegacyAgentSubject(s.id), kept, again)
}

func TestTheFirstHeartbeatAfterAnUnsubscribeAtANewOrderWritesOnce(t *testing.T) {
	t.Parallel()
	const a, removed = "notifications.team.after-unsubscribe-a", "notifications.team.after-unsubscribe-removed"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_after_unsubscribe", a, removed)
	s.body = s.body.with("interest_order", 10)
	c.keep(t, s)
	requireApplied(t, c.a.unsubscribeOrdered(t, s, 11, removed), "the unsubscribe of "+removed+" at order 11")
	s.body = s.body.with("interest_order", 12).with("topics", []string{a})
	c.register(t, s, "the first heartbeat after the unsubscribe, at order 12", wantFullPath)
	c.register(t, s, "the heartbeat after it, which sends order 12 again", wantUnchangedPath)
}

func TestAReusedHeartbeatThatLandsAfterANewerUnsubscribeIsRefusedAndTheNextIsApplied(t *testing.T) {
	t.Parallel()
	const a, removed = "notifications.team.reused-a", "notifications.team.reused-removed"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_reused", a, removed)
	s.body = s.body.with("interest_order", 10)
	c.keep(t, s)
	requireApplied(t, c.a.unsubscribeOrdered(t, s, 11, removed), "the unsubscribe of "+removed+" at order 11")
	c.register(t, s, "the heartbeat that reuses order 10 and still names "+removed,
		causeWant{path: causeFull, status: http.StatusConflict, reason: orderSupersededReason})
	c.requireRowTopics(t, s, "after the reused heartbeat", contracts.LegacyAgentSubject(s.id), a)
	s.body = s.body.with("interest_order", 12).with("topics", []string{a})
	c.register(t, s, "the next heartbeat, at order 12", wantFullPath)
}

// A numbered heartbeat that reaches a listener after a newer unsubscribe of its session landed
// through another listener is refused while this listener's copy of the session's row still holds
// the row from before that unsubscribe. With the copy's watch stopped, the heartbeat finds its kept
// registration and the copy's row unchanged, the unchanged path's case. With the copy's direct get
// one write behind as well and no kept registration, the full path's write reads the row from
// before the unsubscribe and would skip on it, so no compare-and-swap refuses the heartbeat. Either
// way the 409 leaves the row and the session's consumer filter without the topic the unsubscribe
// removed.
func TestANumberedHeartbeatBelowANewerUnsubscribeIsRefusedWhileThisListenersCopyLags(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.lagging-kept", "notifications.team.lagging-removed"
	for _, tc := range []struct {
		name   string
		behind bool
	}{
		{name: "a copy whose watch stopped, on the unchanged path"},
		{name: "a copy whose watch stopped and whose direct get is one write behind, on the full path", behind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCauseCase(t, causeRigConfig{})
			s := newCauseSession(t, "order_lagging", kept, removed)
			s.body = s.body.with("interest_order", 10)
			c.keep(t, s)
			before, err := openInterestBucket(t, c.url).Get(s.id)
			if err != nil {
				t.Fatalf("read the interest row of %s at order 10: %v", s.id, err)
			}
			c.a.harness.registry.StopWatch()
			b := c.second(t, causeRigConfig{})
			requireApplied(t, b.unsubscribeOrdered(t, s, 11, removed), "the unsubscribe of "+removed+" at order 11 through a second listener")
			if cached, _ := c.a.harness.registry.Cached(s.id); !slices.Contains(cached.Topics, removed) {
				t.Fatalf("UNKNOWN: the first listener's copy of %s's row is %v once its watch stopped, without %s, so the row tests no copy that lags", s.id, cached.Topics, removed)
			}
			if tc.behind {
				holdInterestCopyAt(t, c.a.harness.registry, before)
				if _, revision, err := c.a.harness.registry.RefreshAt(testwait.Context(t), s.id); err != nil || revision != before.Revision() {
					t.Fatalf("UNKNOWN: a direct get of %s through the first listener answers revision %d (%v), want %d, the row before the unsubscribe", s.id, revision, err, before.Revision())
				}
				c.a.deps.consumers.registrations.clear()
			}
			c.register(t, s, "the delayed heartbeat at order 10, below the unsubscribe's 11",
				causeWant{path: causeFull, status: http.StatusConflict, reason: orderSupersededReason})
			row, _, err := b.harness.registry.FromLeader(testwait.Context(t), s.id)
			want := slices.Sorted(slices.Values([]string{contracts.LegacyAgentSubject(s.id), kept}))
			if err != nil || !slices.Equal(slices.Sorted(slices.Values(row.Topics)), want) {
				t.Fatalf("after the refused heartbeat the leader holds %s's row as %v (%v); want %v", s.id, row.Topics, err, want)
			}
			if filters := c.a.filters(t, s.id); slices.Contains(filters, removed) {
				t.Fatalf("after the refused heartbeat %s's consumer filters on %v, with %s, which the unsubscribe at order 11 removed", s.id, filters, removed)
			}
		})
	}
}

type heldFirstDecode struct {
	noCensusRecordHooks
	held            atomic.Bool
	reached, resume chan struct{}
}

func (h *heldFirstDecode) registrationDecoded() {
	if h.held.CompareAndSwap(false, true) {
		close(h.reached)
		<-h.resume
	}
}

// On an edge listener, an older registration at order 5, whose token holds PRIV alone, waits before
// the registration lock while a newer one at order 6, whose token holds PRIV and SECOND, follows
// SECOND's issues. The older one then resumes and is refused 409, and it leaves the newer one's
// admission as it stands: SECOND's event reaches the session before a marker stored after it.
func TestAnOlderRegistrationTheEdgeRefusesLeavesTheNewerOnesAdmissionStanding(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_order_admission"
	const privIssues, secondIssues = "notifications.dispatch.issue.PRIV.>", "notifications.dispatch.issue.SECOND.>"
	rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"})
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	hold := &heldFirstDecode{reached: make(chan struct{}), resume: make(chan struct{})}
	records := newTestCensusRecords(t, io.Discard)
	records.hooks = hold
	rig.deps.records = records

	older := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", rig.projectsToken(sessionID, "older", "PRIV"), orderedRegistration(t, sessionID, 5, privIssues))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, older)
		answered <- recorder
	}()
	testwait.Receive(t, "the older registration at order 5 to wait before the registration lock", hold.reached)
	requireStatus(t, rig.call(t, http.MethodPost, rig.projectsToken(sessionID, "newer", "PRIV", "SECOND"), "/v1/interests/subscribe", orderedRegistration(t, sessionID, 6, privIssues, secondIssues)),
		http.StatusOK, "the newer registration at order 6, whose token holds PRIV and SECOND")
	close(hold.resume)
	requireOrderSuperseded(t, testwait.Receive(t, "the older registration's answer", answered), "the older registration at order 5, whose token holds PRIV alone", 6)

	event, _ := rig.storeEvent(t, "notifications.dispatch.issue.SECOND.SECOND-1.comment.created")
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	if first := standIn.receive(t, 1)[0]; first.item.EventID != event.EventID {
		t.Fatalf("the session's first frame after the refused older registration is %s on %s, want SECOND's event %s: the refused registration narrowed the newer one's admission",
			first.item.EventID, first.item.Topic, event.EventID)
	}
	standIn.noneBefore(t, marker)
}

// On an edge listener, a registration at order 5, whose token holds PRIV alone, passes its first
// plan, and a numbered unsubscribe at order 6 of another of the session's topics commits before that
// plan's compare-and-swap: the second plan refuses the registration 409, and the session keeps the
// admission of its registration at order 4, whose token holds PRIV and SECOND, so SECOND's event,
// sent after both answers, reaches it before a marker.
func TestARegistrationRefusedOnItsSecondPlanLeavesTheEdgeAdmissionItFound(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_order_second_plan"
	const privIssue, privOther, secondIssues = "notifications.dispatch.issue.PRIV.PRIV-1.>", "notifications.dispatch.issue.PRIV.PRIV-2.>", "notifications.dispatch.issue.SECOND.>"
	rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"})
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.call(t, http.MethodPost, rig.projectsToken(sessionID, "at-4", "PRIV", "SECOND"), "/v1/interests/subscribe", orderedRegistration(t, sessionID, 4, privIssue, privOther, secondIssues)),
		http.StatusOK, "the registration at order 4, whose token holds PRIV and SECOND")

	var unsubscribed atomic.Bool
	var unsubscribeErr error
	rig.deps.consumers.afterRegisterFilter = func() {
		if unsubscribed.CompareAndSwap(false, true) {
			_, unsubscribeErr = rig.deps.registry.RemoveOrdered(testwait.Context(t), sessionID, []string{privOther}, 6, store.RoleReleaseAuthority{}, nil)
		}
	}
	refused := rig.call(t, http.MethodPost, rig.projectsToken(sessionID, "at-5", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, sessionID, 5, privIssue, privOther))
	rig.deps.consumers.afterRegisterFilter = nil
	if !unsubscribed.Load() || unsubscribeErr != nil {
		t.Fatalf("UNKNOWN: the unsubscribe at order 6 between the first plan and its compare-and-swap ran %t and answered %v, so the row tests no second plan", unsubscribed.Load(), unsubscribeErr)
	}
	requireOrderSuperseded(t, refused, "the registration at order 5, refused on its second plan", 6)

	event, _ := rig.storeEvent(t, "notifications.dispatch.issue.SECOND.SECOND-1.comment.created")
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	if first := standIn.receive(t, 1)[0]; first.item.EventID != event.EventID {
		t.Fatalf("the session's first frame after the registration refused on its second plan is %s on %s, want SECOND's event %s: the refused registration narrowed the admission of the one at order 4",
			first.item.EventID, first.item.Topic, event.EventID)
	}
	standIn.noneBefore(t, marker)
}

// On an edge listener, a registration at order 5 whose token holds PRIV alone, below the order 6
// the session's row stores, is refused 409 and releases no role claim: INFRA's role, which the
// session claimed with the token of its registration at order 6, which holds PRIV and INFRA, stays
// the session's.
func TestARegistrationRefusedAsSupersededReleasesNoRoleOfAProjectItsTokenLacks(t *testing.T) {
	t.Parallel()
	const sessionID, privIssues, infraRole = "ses_edge_order_role_release", "notifications.dispatch.issue.PRIV.>", "legion-infra-infra-9-reviewer"
	rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
	onStillClock(rig.deps, rig.harness.sessionClock)
	wide := rig.projectsToken(sessionID, "at-6", "INFRA", "PRIV")
	requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, sessionID, 6, privIssues)),
		http.StatusOK, "the registration at order 6, whose token holds PRIV and INFRA")
	requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, infraRole)),
		http.StatusOK, "the claim of "+infraRole)
	requireOrderSuperseded(t, rig.call(t, http.MethodPost, rig.projectsToken(sessionID, "at-5", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, sessionID, 5, privIssues)),
		"the registration at order 5, whose token holds PRIV alone", 6)
	if claim, err := rig.deps.registry.RoleClaim(t.Context(), infraRole); err != nil || claim.HolderSessionID != sessionID {
		t.Fatalf("after the registration refused at order 5 %s's claim reads %+v (%v), want %s's: the refused registration released it", infraRole, claim, err, sessionID)
	}
}

// A registration at order 5 that asks for a topic of a private project its token does not name,
// below the order 6 the session's row stores, is refused 409 before it drops anything: the row
// keeps that project's stored topic, and the session keeps the project's role.
func TestARegistrationRefusedAsSupersededDropsNoTopicOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const sessionID = privIntruder
	stored := "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	public := "notifications.dispatch.issue.PUB.PUB-1.comment.created"
	token := rig.namedToken(sessionID, "INFRA")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", orderedRegistration(t, sessionID, 6, stored, public)),
		http.StatusOK, "the registration at order 6 while PRIV is public")
	requireStatus(t, rig.claimAs(t, token, sessionID, privRole), http.StatusOK, "the claim of PRIV's role while PRIV is public")
	rig.makePrivate(t, "PRIV")
	requireOrderSuperseded(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", orderedRegistration(t, sessionID, 5, "notifications.dispatch.issue.PRIV.PRIV-2.comment.created")),
		"the registration at order 5 asking for a PRIV topic", 6)
	row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), sessionID)
	if err != nil || !slices.Contains(row.Topics, stored) || !slices.Contains(row.Topics, public) {
		t.Fatalf("after the registration refused at order 5 the leader's row holds %v (%v), want %s and %s kept", row.Topics, err, stored, public)
	}
	if holder := rig.holder(t, privRole); holder != sessionID {
		t.Fatalf("after the registration refused at order 5 %s is held by %q, want %s", privRole, holder, sessionID)
	}
}

// A numbered heartbeat at the order the session's row stores takes the full path, and is applied,
// while this listener's copy of the row lags a rewrite another listener made at that same order:
// an unsubscribe with no order keeps the row's order and moves its revision, and the heartbeat, a
// retry of the call that drew its order, names the removed topic again.
func TestANumberedHeartbeatAtTheStoredOrderTakesTheFullPathOnceTheLeadersRevisionMoved(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.moved-kept", "notifications.team.moved-removed"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_moved_revision", kept, removed)
	s.body = s.body.with("interest_order", 10)
	c.keep(t, s)
	c.a.harness.registry.StopWatch()
	b := c.second(t, causeRigConfig{})
	requireApplied(t, b.unsubscribeOrdered(t, s, 0, removed), "the unsubscribe of "+removed+" with no order through a second listener")
	if cached, _ := c.a.harness.registry.Cached(s.id); !slices.Contains(cached.Topics, removed) {
		t.Fatalf("UNKNOWN: the first listener's copy of %s's row is %v once its watch stopped, without %s, so the row tests no copy that lags", s.id, cached.Topics, removed)
	}
	c.register(t, s, "the heartbeat at order 10, the order the row still stores", wantFullPath)
	row, _, err := b.harness.registry.FromLeader(testwait.Context(t), s.id)
	if err != nil || row.InterestOrder != 10 || !slices.Contains(row.Topics, removed) {
		t.Fatalf("after the heartbeat the leader holds %s's row at order %d with %v (%v); want order 10 with %s again", s.id, row.InterestOrder, row.Topics, err, removed)
	}
}

func TestARoleClaimsAnswerCarriesNoInterestOrder(t *testing.T) {
	t.Parallel()
	const a, role = "notifications.team.claim-answer-a", "order-claim-answer-role"
	rig := newInterestRig(t)
	requireApplied(t, rig.register(t, 5, a), "the registration at order 5")
	claim := postInterestRequest(t, rig.mux, "/v1/roles/set", map[string]any{"session_id": interestSession, "role": role})
	requireApplied(t, claim, "the claim of "+role)
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(claim.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", claim.Body.String(), err)
	}
	if order, leaked := answer["interest_order"]; leaked {
		t.Fatalf("the claim's answer %s carries interest_order %s, a key no interest answer declares", claim.Body.String(), order)
	}
	var topics []string
	if err := json.Unmarshal(answer["topics"], &topics); err != nil || !slices.Contains(topics, contracts.RoleTopicPrefix+role) {
		t.Fatalf("the claim's answer %s carries topics %v (%v), want the row's topics with %s", claim.Body.String(), topics, err, contracts.RoleTopicPrefix+role)
	}
}

func TestTheFencesOneAssumptionIsThatANewPodsClockLagsTheOldPodsByLessThanTheGapBetweenTheirSends(t *testing.T) {
	t.Parallel()
	const a, b, late = "notifications.team.assumed-a", "notifications.team.assumed-b", "notifications.team.assumed-late"
	rig := newInterestRig(t)
	requireApplied(t, rig.registerAs(t, "instance-fast", 1000, a), "the stopped process's registration at order 1000")
	requireOrderSuperseded(t, rig.registerAs(t, "instance-slow", 400, a, b), "the new process's first registration at order 400", 1000)
	requireApplied(t, rig.registerAs(t, "instance-slow", 1001, a, b), "the new process's resend at order 1001")
	landed := rig.registerAs(t, "instance-fast", 1500, a, late)
	stored, err := rig.deps.registry.Get(testwait.Context(t), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if landed.Code != http.StatusOK || !slices.Contains(stored.Topics, late) {
		t.Fatalf("this row records the fence's one assumption, not wanted behaviour: a new pod whose clock is behind the old pod's by more than the gap between the old process's last send and the new process's first lets the stopped process's late request through. The late registration at order 1500 was answered %d, body %s, and the row holds %v; the row expects it applied (200, %s in the row), which shows the bound exists",
			landed.Code, landed.Body.String(), stored.Topics, late)
	}
}

func TestARegistrationRefusedAsSupersededRecordsNoRenewalFailureWhileAnotherRefusalBeforeTheRenewalDoes(t *testing.T) {
	t.Parallel()
	c, entries := newGuardCase(t)
	window := roleClaimLiveWindow(c.a.deps)
	holding := func(t *testing.T, name, role string) guardSession {
		t.Helper()
		s := guardSession{newCauseSession(t, name, "notifications.team.order-guard"), role}
		s.body = s.body.with("client_instance_id", holdingProcess).with("interest_order", 10)
		c.register(t, s.causeSession, "the first registration, at order 10", wantFullPath)
		awaitPulled(t, c.a.consumers, []string{s.id})
		claimFor(t, c, s)
		c.fullThenUnchanged(t, s.causeSession, "the claim of "+role+", at order 10")
		if failure, failed := c.a.harness.registry.RenewalFailedWithin(store.RoleClaimKeyOf(role), s.id, window); failed {
			t.Fatalf("UNKNOWN: %s's renewal of %s failed before the refused registration (%v), so the row tests nothing", s.id, role, failure.Err)
		}
		return s
	}

	t.Run("A a registration refused as superseded records no renewal failure and a second process takes the role", func(t *testing.T) {
		s := holding(t, "guard_superseded", "order-guard-superseded-role")
		key := store.RoleClaimKeyOf(s.role)
		c.registerBody(t, s.causeSession, s.body.with("interest_order", 9), "the registration at order 9, below the 10 the row stores",
			causeWant{path: causeFull, status: http.StatusConflict, reason: orderSupersededReason})
		if failure, failed := c.a.harness.registry.RenewalFailedWithin(key, s.id, window); failed {
			t.Errorf("the registration refused as superseded recorded a renewal failure of %s for %s at %s: %v; want none: the newer call the row applied answers for the claim's renewal",
				s.role, s.id, failure.At.Format(time.RFC3339Nano), failure.Err)
		}
		ageRoleClaimBy(t, c.a.harness.client, s.role, 2*window)
		recorder := claimThrough(t, c.a.mux, s.id, s.role, secondProcess)
		arm := fmt.Sprintf("%s: role %s's renewal for %s failed on this listener", grantGuardPrefix, key, s.id)
		if strings.Contains(recorder.Body.String(), arm) {
			t.Fatalf("the second process's claim of %s after the superseded registration was refused by the grant guard's renewal-failure arm: %d %s; want that arm absent, since the superseded registration renewed nothing it should have",
				s.role, recorder.Code, recorder.Body.String())
		}
		if recorder.Code != http.StatusOK {
			t.Fatalf("the second process's claim of %s, whose claim is older than the %s live window, was answered %d %s; want 200", s.role, window, recorder.Code, recorder.Body.String())
		}
		if held := storedRoleClaim(t, c.a.harness.registry, key); held.ClientInstanceID != secondProcess {
			t.Fatalf("after the second process's granted claim the stored claim of %s names the process %q, want %q", s.role, held.ClientInstanceID, secondProcess)
		}
	})

	t.Run("B a registration whose entry write failed before its renewal records the failure and the grant guard refuses a second process", func(t *testing.T) {
		s := holding(t, "guard_entry_failed", "order-guard-entry-failed-role")
		key := store.RoleClaimKeyOf(s.role)
		failed := failNextEntryWrite(entries, s.id)
		c.registerBody(t, s.causeSession, s.body.with("interest_order", 11), "the registration at order 11, above the 10 the row stores, whose entry write failed",
			causeWant{path: causeFull, status: http.StatusServiceUnavailable})
		entries.beforeSend = nil
		if !failed.Load() {
			t.Fatalf("the plant did not take: the registration of %s at order 11 sent no entry write", s.id)
		}
		if failure, recorded := c.a.harness.registry.RenewalFailedWithin(key, s.id, window); !recorded || !strings.Contains(failure.Err.Error(), errEntryWritePlanted.Error()) {
			t.Errorf("after the failed entry write of %s the record of %s's renewal is %+v (recorded %t), want the entry write's failure", s.id, s.role, failure, recorded)
		}
		ageRoleClaimBy(t, c.a.harness.client, s.role, 2*window)
		recorder := claimThrough(t, c.a.mux, s.id, s.role, secondProcess)
		requireGuardRefusal(t, recorder, key, s.id, fmt.Sprintf("role %s's renewal for %s failed on this listener", key, s.id))
		if held := storedRoleClaim(t, c.a.harness.registry, key); held.ClientInstanceID != holdingProcess {
			t.Fatalf("the stored claim of %s names the process %q after the refused claim, want %q: a claim refused writes nothing", s.role, held.ClientInstanceID, holdingProcess)
		}
	})
}

// otherEdgeListener is a second edge listener over the first's NATS server: another
// replica of one edge deployment, serving the same projects and checking tokens against the same
// broker, so the session's caller can call either. Its relays are unowned, so the first listener
// keeps the session's delivery.
func otherEdgeListener(t *testing.T, first *edgeRig) *edgeRig {
	t.Helper()
	other := newEdgeRigServing(t, first.projects)
	other.relays.setOwned(false)
	other.broker, other.caller = first.broker, first.caller
	other.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, first.broker), edgeProjects: first.projects, logger: other.harness.config.logger}, other.mux)
	return other
}

// stopRoleWatch stops the registry's watch of the role claim bucket and nothing else. The
// copy of the claims keeps what it held and stays servable (a stopped kvwatch watcher stays
// following), so it lags every claim written after this call: the role watch lagging.
func stopRoleWatch(registry *store.Registry) {
	field := reflect.ValueOf(registry).Elem().FieldByName("roleWatcher")
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher).Stop()
}

// afterRowWriteJS runs after once, right after the first write of key's interest row whose
// value names order lands at the server: after the row's compare-and-swap, before the registry or
// the listener acts on its answer.
type afterRowWriteJS struct {
	jetstream.KeyValue
	key   string
	order []byte
	armed *atomic.Bool
	after func()
}

func (j afterRowWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := j.KeyValue.Update(ctx, key, value, revision)
	if err == nil && key == j.key && bytes.Contains(value, j.order) && j.armed.CompareAndSwap(true, false) {
		j.after()
	}
	return written, err
}

// afterRowWrite runs after once, right after registry's first write of sessionID's interest
// row at interest order order lands. It needs no hook of the listener's own, so it holds wherever
// a registration's other effects sit around its row write.
func afterRowWrite(t *testing.T, registry *store.Registry, sessionID string, order uint64, after func()) {
	t.Helper()
	armed := &atomic.Bool{}
	armed.Store(true)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		hooked := afterRowWriteJS{KeyValue: current.WatchHandle(), key: sessionID, order: []byte(fmt.Sprintf(`"interest_order":%d`, order)), armed: armed, after: after}
		return bus.NewKeyValue(current.Legacy(), hooked, current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
}

// registrationHeldAfterRowWrite sends a registration through rig on a goroutine of its own
// and holds it right after its row write at order lands (afterRowWrite) until release is
// called, which the test's end also does. reached closes once the hold is reached, and answered
// carries the registration's answer.
func registrationHeldAfterRowWrite(t *testing.T, rig *edgeRig, sessionID string, order uint64, token, body string) (<-chan struct{}, func(), <-chan *httptest.ResponseRecorder) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	afterRowWrite(t, rig.deps.registry, sessionID, order, func() {
		close(reached)
		<-resume
	})
	request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, body)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	return reached, release, answered
}

// awaitHold waits for a registration registrationHeldAfterRowWrite sent to reach its
// hold, and ends the test as UNKNOWN where it answered first or reached nothing in the wait bound.
func awaitHold(t *testing.T, reached <-chan struct{}, answered <-chan *httptest.ResponseRecorder, what string) {
	t.Helper()
	select {
	case <-reached:
	case answer := <-answered:
		t.Fatalf("UNKNOWN: %s answered %d %s before a row write of it at its order landed through this listener", what, answer.Code, answer.Body.String())
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("UNKNOWN: %s landed no row write at its order through this listener within %s", what, listenerWaitBound(t))
	}
}

// framesThrough collects the session's frames until the one carrying eventID, or until
// window ends, and answers them and whether that frame came.
func framesThrough(standIn *sessionStandIn, eventID string, window time.Duration) ([]relayedFrame, bool) {
	deadline := time.After(window)
	var frames []relayedFrame
	for {
		select {
		case frame := <-standIn.frames:
			frames = append(frames, frame)
			if frame.item.EventID == eventID {
				return frames, true
			}
		case <-deadline:
			return frames, false
		}
	}
}

// receiveThrough waits for the session's frames until the one carrying eventID, within the
// test's wait bound, and answers them.
func receiveThrough(t *testing.T, standIn *sessionStandIn, eventID string) []relayedFrame {
	t.Helper()
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the frame of %s (frames so far %v)", eventID, frameEvents(frames)), standIn.frames)
		frames = append(frames, frame)
		if frame.item.EventID == eventID {
			return frames
		}
	}
}

func framesCarry(frames []relayedFrame, eventID string) bool {
	return slices.ContainsFunc(frames, func(frame relayedFrame) bool { return frame.item.EventID == eventID })
}

// Witness for finding 2(a) of the reviewer's round-3 review at 6512b8c0. Schedule: on an
// edge listener L serving INFRA and PRIV, a session registered at order 4 under an INFRA and PRIV
// token claims INFRA's role through another replica of the edge, which stores the claim and the
// role's lane in the session's row. L's role watch lags: it is stopped before the claim, so L's copy
// of the claims does not name it. A registration at order 5 under a PRIV token through L drops the
// INFRA lane from the row it writes (holdPlan), and only after that write builds its release's
// candidates (releaseRefused after won), from the row it just wrote and L's lagging copy
// (store.ReleaseRefusedRoleClaims). Neither names INFRA's role, so the registration is answered 200
// and the session's INFRA claim stands. A second case also stops L's watch of the interest rows
// before the claim (stopInterestWatch), so at the registration's decision read L's copy of the
// session's row does not name the lane either (checked inside that read, afterOwnLeaderRead, before
// the read stores the leader's row in the copy), and only the decision read's row from the stream's
// leader does (planted fault 13 snapshots none of that row's lanes). That case also holds L's lock
// of the session's consumer calls from before the claim until that check (holdSessionConsumerLock):
// each read of the row that L makes on its own, such as its relay's restart after the registration
// at order 4, takes that lock and stores the row it read in L's copy, so such a read made after the
// claim would put the lane in the copy before the decision read. The check
// that the leader holds the lane reads it through the other replica, which leaves L's copy as it
// is. Control: L's copy names the claim before the registration at order 5, whose release frees it.
func TestARegistrationThatDropsARoleLaneReleasesTheClaimALaggingRoleWatchHasNotSeen(t *testing.T) {
	t.Parallel()
	const privIssues, infraRole = "notifications.dispatch.issue.PRIV.>", "legion-infra-infra-9-reviewer"
	lane := contracts.RoleTopicPrefix + infraRole
	for _, tc := range []struct {
		name    string
		session string
		lagging bool
		rowLags bool
	}{
		{name: "the role watch of the registering listener lags the claim", session: "ses_release_lagging_copy", lagging: true},
		{name: "the role watch and the interest copy of the registering listener lag the claim", session: "ses_release_lagging_row_copy", lagging: true, rowLags: true},
		{name: "control: the role copy of the registering listener names the claim", session: "ses_release_current_copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			other := otherEdgeListener(t, rig)
			wide := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssues)),
				http.StatusOK, "the registration at order 4 under an INFRA and PRIV token")
			if tc.lagging {
				stopRoleWatch(rig.deps.registry)
			}
			release := func() {}
			if tc.rowLags {
				release = holdSessionConsumerLock(t, rig, tc.session)
				stopInterestWatch(rig.deps.registry)
			}
			requireStatus(t, other.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, infraRole)),
				http.StatusOK, "the claim of "+infraRole+" through the other replica")
			if claim, err := other.deps.registry.RoleClaim(testwait.Context(t), infraRole); err != nil || claim.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: after the claim through the other replica %s's claim reads %+v (%v), want %s's", infraRole, claim, err, tc.session)
			}
			if row, _, err := other.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the claim the leader holds %s's row as %v (%v), want %s among its topics", tc.session, row.Topics, err, lane)
			}
			copied := func() ([]string, error) { return rig.deps.registry.RolesHeldBy(tc.session) }
			if tc.lagging {
				if held, err := copied(); err != nil || slices.Contains(held, infraRole) {
					t.Fatalf("UNKNOWN: the registering listener's role copy answers %v (%v) for %s, want a servable copy without %s: its watch did not lag", held, err, tc.session, infraRole)
				}
			} else {
				testwait.Eventually(t, "the registering listener's role copy to name "+infraRole, func() bool {
					held, err := copied()
					return err == nil && slices.Contains(held, infraRole)
				})
			}
			var decisionRead struct {
				ran  bool
				row  []string
				held []string
				err  error
			}
			if tc.rowLags {
				afterOwnLeaderRead(t, rig.deps.registry, tc.session, func() {
					cached, _ := rig.deps.registry.Cached(tc.session)
					held, err := rig.deps.registry.RolesHeldBy(tc.session)
					decisionRead.ran, decisionRead.row, decisionRead.held, decisionRead.err = true, cached.Topics, held, err
					release()
				})
			}
			narrower := sendOnRig(rig, markedOwn(brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", rig.projectsToken(tc.session, "narrow", "PRIV"), orderedRegistration(t, tc.session, 5, privIssues))))
			release()
			if tc.rowLags {
				switch {
				case !decisionRead.ran:
					t.Fatalf("UNKNOWN: the registration at order 5 (answered %d %s) read no row from the stream's leader, so its decision read was not seen", narrower.Code, narrower.Body.String())
				case slices.Contains(decisionRead.row, lane) || decisionRead.err != nil || slices.Contains(decisionRead.held, infraRole):
					t.Fatalf("UNKNOWN: at the registration's decision read the registering listener's copy held %s's row as %v and named the roles %v (%v), want a servable copy naming neither %s nor %s: its copies did not lag",
						tc.session, decisionRead.row, decisionRead.held, decisionRead.err, lane, infraRole)
				}
			}
			if narrower.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token answered %d %s, want 200", narrower.Code, narrower.Body.String())
			}
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 5 || slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the registration at order 5 the leader holds %s's row at order %d with %v (%v), want order 5 without %s", tc.session, row.InterestOrder, row.Topics, err, lane)
			}
			claim, err := other.deps.registry.RoleClaim(testwait.Context(t), infraRole)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration at order 5: %v", infraRole, err)
			}
			if claim.HolderSessionID == tc.session {
				t.Errorf("the registration at order 5 under a PRIV token answered 200 and dropped %s from the row, and %s's claim still names %s (revision %d): the session holds a role of a project its token does not list; the answer was %s",
					lane, infraRole, tc.session, claim.Revision, narrower.Body.String())
			}
		})
	}
}

// Witness for finding 2(b) of the reviewer's round-3 review at 6512b8c0, the plan's
// required catch "the older registration's late release after a newer one applies must leave the
// newer one's claim". Schedule: on an edge listener L serving INFRA and PRIV, a session registered
// at order 4 under an INFRA and PRIV token registers through L at order 5 under a PRIV token (R5).
// Right after R5's row write lands at the server (afterRowWrite: before R5's entry write,
// its consumer's repair and its role release), the session registers at order 6 under an INFRA and
// PRIV token through another replica of the edge (R6) and claims INFRA's role there, and L's role
// copy names that claim. R5 then resumes: its release, built after its write, finds the INFRA
// claim, which R6 granted after R5's write, and force-releases it (releaseHeldRoleClaim). Control:
// R6 and its claim land after R5's answer, and the claim stands.
func TestAnOlderRegistrationsRoleReleaseLeavesANewerRegistrationsClaimStanding(t *testing.T) {
	t.Parallel()
	const privIssues, infraIssues, infraRole = "notifications.dispatch.issue.PRIV.>", "notifications.dispatch.issue.INFRA.>", "legion-infra-infra-9-reviewer"
	for _, tc := range []struct {
		name    string
		session string
		during  bool
	}{
		{name: "the newer registration and its claim land right after the older registration's row write", session: "ses_release_newer_grant", during: true},
		{name: "control: the newer registration and its claim land after the older registration's answer", session: "ses_release_newer_grant_after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			other := otherEdgeListener(t, rig)
			wide := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssues)),
				http.StatusOK, "the registration at order 4 under an INFRA and PRIV token")
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			newer := func() {
				requireStatus(t, other.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 6, privIssues, infraIssues)),
					http.StatusOK, "the registration at order 6 under an INFRA and PRIV token through the other replica")
				requireStatus(t, other.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, infraRole)),
					http.StatusOK, "the claim of "+infraRole+" through the other replica")
				testwait.Eventually(t, "the older registration's listener's role copy to name the claim made through the other replica", func() bool {
					held, err := rig.deps.registry.RolesHeldBy(tc.session)
					return err == nil && slices.Contains(held, infraRole)
				})
			}
			narrow, body := rig.projectsToken(tc.session, "narrow", "PRIV"), orderedRegistration(t, tc.session, 5, privIssues)
			var older *httptest.ResponseRecorder
			if tc.during {
				reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, narrow, body)
				awaitHold(t, reached, answered, "the registration at order 5 under a PRIV token")
				newer()
				release()
				older = testwait.Receive(t, "the answer of the registration at order 5", answered)
			} else {
				older = rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", body)
				if older.Code != http.StatusOK {
					t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token answered %d %s, want 200", older.Code, older.Body.String())
				}
				newer()
			}
			claim, err := other.deps.registry.RoleClaim(testwait.Context(t), infraRole)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after both registrations: %v", infraRole, err)
			}
			switch {
			case claim.HolderSessionID != tc.session:
				t.Errorf("the registration at order 5 under a PRIV token answered %d (%s), and %s's claim, granted through the other replica to the registration at order 6 under an INFRA and PRIV token after the older one's row write, then reads %+v: the older registration's release deleted the newer registration's grant",
					older.Code, older.Body.String(), infraRole, claim)
			case older.Code != http.StatusOK && older.Code != http.StatusConflict:
				t.Fatalf("UNKNOWN: the registration at order 5 answered %d %s, so its release may not have run", older.Code, older.Body.String())
			}
		})
	}
}

// Witness for finding 4(a) of the reviewer's round-3 review at 6512b8c0, a required catch
// of the plan. Schedule: on an edge listener serving PRIV and SECOND, a session registered at
// order 4 under a PRIV and SECOND token follows PRIV-1's and PRIV-2's issues and SECOND's issues,
// and its relay pulls for it. A registration at order 5 under a PRIV token changes the session's
// consumer filter (at 6512b8c0 to its plan, which drops SECOND's issues: holdPlan). Right after
// that change (afterRegisterFilter), SECOND's event is stored, then a marker on the session's
// agent subject, which the relay's waiting pull delivers, so the consumer looks for its next
// message past SECOND's event; then an unsubscribe at order 6 of PRIV-2's issues commits, so the
// registration's second plan refuses it 409. SECOND's event must reach the session, during that
// window or after the 409, before a marker stored after the 409. At 6512b8c0 the narrowed filter
// moved the consumer past it and the filter set back after the 409 (the deferred settle) does not
// rewind it. Control: SECOND's event is stored after the 409, under the restored filter.
func TestAMessageStoredUnderARefusedRegistrationsNarrowedFilterIsDelivered(t *testing.T) {
	t.Parallel()
	const (
		privIssue    = "notifications.dispatch.issue.PRIV.PRIV-1.>"
		privOther    = "notifications.dispatch.issue.PRIV.PRIV-2.>"
		secondIssues = "notifications.dispatch.issue.SECOND.>"
		secondEvent  = "notifications.dispatch.issue.SECOND.SECOND-1.comment.created"
	)
	for _, tc := range []struct {
		name    string
		session string
		during  bool
	}{
		{name: "SECOND's event and a pulled marker are stored right after the refused registration changed the filter", session: "ses_narrowed_pull", during: true},
		{name: "control: SECOND's event is stored after the refused registration's 409", session: "ses_narrowed_pull_after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"})
			agent := contracts.LegacyAgentSubject(tc.session)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			requireStatus(t, rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "at-4", "PRIV", "SECOND"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssue, privOther, secondIssues)),
				http.StatusOK, "the registration at order 4 under a PRIV and SECOND token")
			warm, _ := rig.storeEvent(t, agent)
			if first := standIn.receive(t, 1)[0]; first.item.EventID != warm.EventID {
				t.Fatalf("UNKNOWN: the session's first frame is %s on %s, want the warm-up %s on its agent subject", first.item.EventID, first.item.Topic, warm.EventID)
			}
			var ran atomic.Bool
			var unsubscribeErr error
			var second, mark contracts.Envelope
			var window []relayedFrame
			pulled := false
			rig.deps.consumers.afterRegisterFilter = func() {
				if !ran.CompareAndSwap(false, true) {
					return
				}
				if tc.during {
					second, _ = rig.storeEvent(t, secondEvent)
					mark, _ = rig.storeEvent(t, agent)
					window, pulled = framesThrough(standIn, mark.EventID, listenerWaitBound(t))
				}
				_, unsubscribeErr = rig.deps.registry.RemoveOrdered(testwait.Context(t), tc.session, []string{privOther}, 6, store.RoleReleaseAuthority{}, nil)
			}
			refused := rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "at-5", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 5, privIssue, privOther))
			if !ran.Load() || unsubscribeErr != nil {
				t.Fatalf("UNKNOWN: the window after the registration at order 5 set its filter ran %t and its unsubscribe at order 6 answered %v", ran.Load(), unsubscribeErr)
			}
			if refused.Code != http.StatusConflict {
				t.Fatalf("UNKNOWN: the registration at order 5 answered %d %s, want 409 from its second plan", refused.Code, refused.Body.String())
			}
			if tc.during && !pulled {
				t.Fatalf("UNKNOWN: the marker %s stored after SECOND's event %s did not reach the session while the registration's filter stood (frames %v), so no pull looked past SECOND's event", mark.EventID, second.EventID, frameEvents(window))
			}
			if !tc.during {
				second, _ = rig.storeEvent(t, secondEvent)
			}
			marker, _ := rig.storeEvent(t, agent)
			after := receiveThrough(t, standIn, marker.EventID)
			if !framesCarry(window, second.EventID) && !framesCarry(after, second.EventID) {
				evidence := fmt.Sprintf("frames during the window %v, after the 409 %v", frameEvents(window), frameEvents(after))
				if info, err := rig.consumers.Info(testwait.Context(t), tc.session); err == nil {
					evidence += fmt.Sprintf("; the consumer's ack floor is stream sequence %d, its delivered stream sequence %d, its filters %v", info.AckFloor.Stream, info.Delivered.Stream, info.Config.FilterSubjects)
				}
				t.Errorf("SECOND's event %s, stored while the registration at order 5 had changed the session's filter and before the marker %s its relay pulled then, never reached the session, through the marker %s stored after that registration's 409 (%s): the filter set back after the 409 did not rewind the pull that moved past it",
					second.EventID, mark.EventID, marker.EventID, evidence)
			}
		})
	}
}

// Row for the plan's required catch "a message on an added topic published between the row
// write and the filter update, with a matching pull waiting, must be delivered", run at 6512b8c0.
// Schedule: on an edge listener serving PRIV, a session registered at order 4 under a PRIV token
// follows PRIV-1's issues, and its relay pulls for it. A registration at order 5 adds PRIV-2's
// issues. Right after its row write lands at the server (afterRowWrite: after the row's
// compare-and-swap, before the listener acts on it, so before any consumer filter write the
// registration makes after its row), PRIV-2's event is stored, then a marker on the session's
// agent subject, which the relay's waiting pull answers, so the consumer looks for its next
// message past PRIV-2's event. PRIV-2's event must reach the session, during that window or after
// the registration's answer, before a marker stored after that answer. At 6512b8c0 the
// registration sets the filter before its row write (registerPass), so the filter already holds
// PRIV-2's issues in the window. Control: PRIV-2's event is stored after the registration's answer.
func TestAMessageOnAnAddedTopicStoredAfterTheRowWriteReachesTheSession(t *testing.T) {
	t.Parallel()
	const (
		privIssue  = "notifications.dispatch.issue.PRIV.PRIV-1.>"
		privOther  = "notifications.dispatch.issue.PRIV.PRIV-2.>"
		otherEvent = "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	)
	for _, tc := range []struct {
		name    string
		session string
		during  bool
	}{
		{name: "the added topic's event and a pulled marker are stored right after the registration's row write", session: "ses_added_after_row", during: true},
		{name: "control: the added topic's event is stored after the registration's answer", session: "ses_added_after_answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV"})
			agent := contracts.LegacyAgentSubject(tc.session)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			token := rig.projectsToken(tc.session, "priv", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssue)),
				http.StatusOK, "the registration at order 4 of PRIV-1's issues")
			warm, _ := rig.storeEvent(t, agent)
			if first := standIn.receive(t, 1)[0]; first.item.EventID != warm.EventID {
				t.Fatalf("UNKNOWN: the session's first frame is %s on %s, want the warm-up %s on its agent subject", first.item.EventID, first.item.Topic, warm.EventID)
			}
			var added, mark contracts.Envelope
			var window []relayedFrame
			body := orderedRegistration(t, tc.session, 5, privIssue, privOther)
			if tc.during {
				reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, token, body)
				awaitHold(t, reached, answered, "the registration at order 5 adding PRIV-2's issues")
				added, _ = rig.storeEvent(t, otherEvent)
				mark, _ = rig.storeEvent(t, agent)
				frames, pulled := framesThrough(standIn, mark.EventID, listenerWaitBound(t))
				window = frames
				release()
				requireStatus(t, testwait.Receive(t, "the answer of the registration at order 5", answered), http.StatusOK, "the registration at order 5 adding PRIV-2's issues")
				if !pulled {
					t.Fatalf("UNKNOWN: the marker %s stored after PRIV-2's event %s did not reach the session in the window after the row write (frames %v), so no pull looked past PRIV-2's event", mark.EventID, added.EventID, frameEvents(window))
				}
			} else {
				requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", body), http.StatusOK, "the registration at order 5 adding PRIV-2's issues")
				added, _ = rig.storeEvent(t, otherEvent)
			}
			marker, _ := rig.storeEvent(t, agent)
			after := receiveThrough(t, standIn, marker.EventID)
			if !framesCarry(window, added.EventID) && !framesCarry(after, added.EventID) {
				evidence := fmt.Sprintf("frames during the window %v, after the answer %v", frameEvents(window), frameEvents(after))
				if info, err := rig.consumers.Info(testwait.Context(t), tc.session); err == nil {
					evidence += fmt.Sprintf("; the consumer's ack floor is stream sequence %d, its delivered stream sequence %d, its filters %v", info.AckFloor.Stream, info.Delivered.Stream, info.Config.FilterSubjects)
				}
				t.Errorf("PRIV-2's event %s, stored right after the registration at order 5 that added PRIV-2's issues wrote its row and before the marker %s the relay's waiting pull answered then, never reached the session, through the marker %s stored after the registration's answer (%s)",
					added.EventID, mark.EventID, marker.EventID, evidence)
			}
		})
	}
}

// Witness for finding 4(b) of the reviewer's round-3 review at 6512b8c0. Schedule: on two
// non-edge listeners A and B over one bucket, a session registered at order 4 through A follows
// KEPT and REMOVED. A registration at order 5 through A sets the session's consumer filter
// (afterRegisterFilter); before its row write, an unsubscribe of REMOVED at order 6 through B
// commits and B sets the filter of its row, and from then A's direct reads of the interest bucket
// answer the row from before that unsubscribe: A's copy is one write behind the leader, as a
// replica of a replicated bucket can be (laggingInterestKV). The registration's second plan, read
// from the leader, refuses it 409. Its deferred repair must leave the unsubscribe's filter: at
// 6512b8c0 it reads the row from A's copy and writes that row's filter, so REMOVED, which the
// unsubscribe at order 6 removed, is back on the session's consumer filter after the 409. A repair
// that reads the row from the leader never reads the copy, and the witness judges only the filter.
// Control: A's copy is current, and the filter after the 409 is the unsubscribe's.
func TestAnUnansweredRegistrationsRepairPutsBackNoTopicANewerUnsubscribeRemoved(t *testing.T) {
	t.Parallel()
	const kept, removed = "notifications.team.repair-kept", "notifications.team.repair-removed"
	for _, tc := range []struct {
		name    string
		session string
		lagging bool
	}{
		{name: "A's copy of the interest bucket is one write behind the unsubscribe", session: "ses_repair_lagging_copy", lagging: true},
		{name: "control: A's copy of the interest bucket is current", session: "ses_repair_current_copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newSessionConsumerRig(t)
			b := newSessionConsumerRig(t)
			a.subscribe(t, orderedRegistration(t, tc.session, 4, kept, removed))
			awaitSessionConsumerStored(t, a.harness.client.Conn, tc.session)
			kv, err := a.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatalf("open the interest bucket: %v", err)
			}
			var stale atomic.Pointer[natsgo.KeyValueEntry]
			var served atomic.Int32
			holdInterestCopyBy(t, a.harness.registry, tc.session, func(int32) (natsgo.KeyValueEntry, error) {
				if entry := stale.Load(); entry != nil {
					served.Add(1)
					return *entry, nil
				}
				return nil, nil
			})
			var ran atomic.Bool
			a.deps.consumers.afterRegisterFilter = func() {
				if !ran.CompareAndSwap(false, true) {
					return
				}
				before, err := kv.Get(tc.session)
				if err != nil {
					t.Errorf("UNKNOWN: read %s's row before the unsubscribe: %v", tc.session, err)
					return
				}
				b.post(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q],"interest_order":6}`, tc.session, removed))
				if tc.lagging {
					stale.Store(&before)
				}
			}
			refused := postInterestRequest(t, a.mux, "/v1/interests/subscribe", map[string]any{"session_id": tc.session, "self_subscribed": true, "topics": []string{kept},
				"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "interest_order": 5})
			if !ran.Load() {
				t.Fatalf("UNKNOWN: the registration at order 5 (answered %d %s) set no consumer filter, so no unsubscribe landed under it", refused.Code, refused.Body.String())
			}
			if refused.Code != http.StatusConflict {
				t.Fatalf("UNKNOWN: the registration at order 5 answered %d %s, want 409 from its second plan", refused.Code, refused.Body.String())
			}
			if row, _, err := a.harness.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 6 || slices.Contains(row.Topics, removed) || !slices.Contains(row.Topics, kept) {
				t.Fatalf("UNKNOWN: after the 409 the leader holds %s's row at order %d with %v (%v), want order 6 with %s and without %s", tc.session, row.InterestOrder, row.Topics, err, kept, removed)
			}
			t.Logf("A's copy answered the row from before the unsubscribe %d times", served.Load())
			own := bus.SessionOwnSubjects(tc.session)
			withRemoved, unsubscribed := bus.SessionConsumerFilters(own, []string{kept, removed}), bus.SessionConsumerFilters(own, []string{kept})
			switch got := a.filters(t, tc.session); {
			case slices.Equal(got, withRemoved):
				t.Errorf("after the registration at order 5 was refused 409, the session's consumer filters on %v, %s among them, which the unsubscribe at order 6 through the other listener removed: the refused registration's repair wrote the filter of the row from before that unsubscribe (A's copy answered it %d times)",
					got, removed, served.Load())
			case !slices.Equal(got, unsubscribed):
				t.Fatalf("UNKNOWN: after the 409 the session's consumer filters on %v, want %v (the unsubscribe's row) or %v (the row before it)", got, unsubscribed, withRemoved)
			}
		})
	}
}

// ownRequestKey marks a request's context as the request a witness drives, so a hook on a
// shared handle fires on that request's own reads and on no other caller's.
type ownRequestKey struct{}

func markedOwn(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ownRequestKey{}, true))
}

func sendOnRig(rig *edgeRig, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	rig.handler.ServeHTTP(recorder, request)
	return recorder
}

// ownLeaderReadKV runs after once, right after the first read of key's interest row from the
// stream's leader that a request markedOwn marked makes: at 6512b8c0 the registration's plan
// (PlanOrderedInterest), its decision read.
type ownLeaderReadKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	key    string
	armed  *atomic.Bool
	after  func()
}

func (kv ownLeaderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	if key == kv.key && ctx.Value(ownRequestKey{}) != nil && kv.armed.CompareAndSwap(true, false) {
		kv.after()
	}
	return entry, err
}

func afterOwnLeaderRead(t *testing.T, registry *store.Registry, sessionID string, after func()) {
	t.Helper()
	armed := &atomic.Bool{}
	armed.Store(true)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(ownLeaderReadKV{KeyValue: current.Legacy(), leader: current, key: sessionID, armed: armed, after: after}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
}

// roleDeleteFault refuses, while armed, each delete of key's role claim record: the write a
// release of that claim makes (releaseReadRoleClaim), whether the release read the claim from the
// copy, a direct get or the stream's leader. Every other delete goes to base.
type roleDeleteFault struct {
	natsgo.KeyValue
	base  bus.KeyValue
	key   string
	armed *atomic.Bool
	hits  *atomic.Int32
}

func (kv roleDeleteFault) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	if key == kv.key && kv.armed.Load() {
		kv.hits.Add(1)
		return fmt.Errorf("the server refused the delete of %s's claim record at revision %d: %w", key, revision, bus.ErrRefused)
	}
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

// failRoleDeletes installs roleDeleteFault on registry's handle of the role claim
// bucket for role, disarmed, and answers its switch and the count of deletes it refused.
func failRoleDeletes(t *testing.T, registry *store.Registry, role string) (*atomic.Bool, *atomic.Int32) {
	t.Helper()
	armed, hits := &atomic.Bool{}, &atomic.Int32{}
	var base bus.KeyValue
	swapRegistryRoleHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(roleDeleteFault{KeyValue: current.Legacy(), base: current, key: role, armed: armed, hits: hits}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryRoleHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return armed, hits
}

// edgeSessionAt6 is an edge listener serving PRIV and SECOND with a stand-in for sessionID,
// whose session is registered at order 6 under a PRIV and SECOND token and whose relay has
// delivered a warm-up message: the edge admits the session to PRIV and SECOND.
func edgeSessionAt6(t *testing.T, sessionID string, configure func(*edgeRig)) (*edgeRig, *sessionStandIn, string) {
	t.Helper()
	rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"})
	if configure != nil {
		configure(rig)
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	wide := rig.projectsToken(sessionID, "wide", "PRIV", "SECOND")
	requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, sessionID, 6, "notifications.dispatch.issue.PRIV.PRIV-1.>")),
		http.StatusOK, "the registration at order 6 under a PRIV and SECOND token")
	return rig, standIn, wide
}

func warmSession(t *testing.T, rig *edgeRig, standIn *sessionStandIn, sessionID string) {
	t.Helper()
	warm, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	if frames := receiveThrough(t, standIn, warm.EventID); len(frames) != 1 {
		t.Fatalf("UNKNOWN: the session's frames through the warm-up %s are %v, want the warm-up alone", warm.EventID, frameEvents(frames))
	}
}

// secondFrameFirst stores a message on the session's SECOND agent subject, then a marker on
// its agent subject, and answers whether the SECOND message reached the session before the marker,
// with the frames through the marker.
func secondFrameFirst(t *testing.T, rig *edgeRig, standIn *sessionStandIn, sessionID string) (bool, []relayedFrame) {
	t.Helper()
	second, _ := rig.storeEvent(t, contracts.AgentSubject("SECOND", sessionID))
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := receiveThrough(t, standIn, marker.EventID)
	return framesCarry(frames, second.EventID), frames
}

// Witness for plan v313 (effect table v6, section 9 item 1) at 6512b8c0. Schedule: on an
// edge listener serving PRIV and SECOND, a session is admitted to PRIV and SECOND by a
// registration at order 6. A registration at order 7 under a PRIV token passes its decision read
// (the plan's leader read and the order check) and changes the consumer filter; right after that
// (afterRegisterFilter) the listener's route clock advances past the registration's request
// budget (registrationBudgetOr), so it fails on its spent budget before the win. There is no claim
// to release, so under v313 the admission narrows to found intersected with the token, PRIV: a
// message on the session's SECOND agent subject stored after the failure is withheld. Under main's
// edge rule (#14291: an edge gives a frame back while the session's admission differs from its
// entry) the narrowed admission differs from the entry at order 6 (PRIV and SECOND), so a marker
// stored after the SECOND message is given back to the server, at two deliveries or more, until the
// client retries the same registration at once or, with no retry, the session's next registration
// (order 8) runs; after its 200 the marker reaches the session once. The SECOND message reaches the
// session neither before nor after it. At 6512b8c0 the loss puts back the found admission
// (edgeAdmit.lost), PRIV and SECOND, which equals the entry, so the SECOND message reaches the
// session. Control: the same registration at order 7 succeeds.
func TestARegistrationThatFailsOnItsBudgetAfterItsDecisionReadNarrowsTheAdmissionToItsToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		session string
		spent   bool
		then    uint64
	}{
		{name: "the registration at order 7 spends its budget after its decision read, and the client retries at once", session: "ses_budget_spent", spent: true, then: 7},
		{name: "the registration at order 7 spends its budget after its decision read, and the next registration follows with no retry", session: "ses_budget_spent_next", spent: true, then: 8},
		{name: "control: the registration at order 7 succeeds", session: "ses_budget_kept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			rig, standIn, _ := edgeSessionAt6(t, tc.session, func(rig *edgeRig) { rig.deps.clock = fake })
			warmSession(t, rig, standIn, tc.session)
			ran := false
			if tc.spent {
				var once atomic.Bool
				rig.deps.consumers.afterRegisterFilter = func() {
					if once.CompareAndSwap(false, true) {
						ran = true
						fake.Advance(rig.deps.registrationBudgetOr())
					}
				}
			}
			answers := watchRelayAnswers(t, rig, tc.session)
			narrow := rig.projectsToken(tc.session, "narrow", "PRIV")
			answer := rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 7, "notifications.dispatch.issue.PRIV.PRIV-1.>"))
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session)
			if tc.spent {
				if !ran {
					t.Fatalf("UNKNOWN: the registration at order 7 (answered %d %s) set no consumer filter, so it passed no decision read before its budget was spent", answer.Code, answer.Body.String())
				}
				if answer.Code != http.StatusServiceUnavailable || err != nil || row.InterestOrder != 6 {
					t.Fatalf("UNKNOWN: the registration at order 7 whose budget was spent answered %d %s and the leader's row is at order %d (%v), want a 503 and the row at order 6: it did not fail before its win", answer.Code, answer.Body.String(), row.InterestOrder, err)
				}
			} else if answer.Code != http.StatusOK || err != nil || row.InterestOrder != 7 {
				t.Fatalf("UNKNOWN: the registration at order 7 answered %d %s and the leader's row is at order %d (%v), want 200 and order 7", answer.Code, answer.Body.String(), row.InterestOrder, err)
			}
			if !tc.spent {
				if reached, frames := secondFrameFirst(t, rig, standIn, tc.session); reached {
					t.Errorf("after the registration at order 7 under a PRIV token answered %d (%s), a message on the session's SECOND agent subject reached it before the marker stored after it (frames %v): the admission still holds SECOND",
						answer.Code, answer.Body.String(), frameEvents(frames))
				}
				return
			}
			second, _ := rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			marker, markerSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			markerFrame := watchedFrame{what: "the marker " + marker.EventID + " on the session's agent subject", eventID: marker.EventID, seq: markerSeq}
			reached, notGivenBack := awaitFramesGivenBack(t, answers, standIn, markerFrame)
			if framesCarry(reached, second.EventID) {
				t.Errorf("after the registration at order 7 under a PRIV token answered %d (%s), a message on the session's SECOND agent subject reached it before %s (frames %v): the admission still holds SECOND",
					answer.Code, answer.Body.String(), thenRegistration(7, tc.then), frameEvents(reached))
				return
			}
			if len(reached) > 0 || len(notGivenBack) > 0 {
				t.Errorf("after the registration at order 7 under a PRIV token answered %d (%s), the edge must give back the marker stored after the SECOND message while the narrowed admission differs from the entry at order 6: %s; the session received %v",
					answer.Code, answer.Body.String(), strings.Join(notGivenBack, "; "), frameEvents(reached))
				return
			}
			then := rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", orderedRegistration(t, tc.session, tc.then, "notifications.dispatch.issue.PRIV.PRIV-1.>"))
			if then.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: %s answered %d %s, want 200", thenRegistration(7, tc.then), then.Code, strings.TrimSpace(then.Body.String()))
			}
			frames, notOnce := awaitFramesDeliveredOnce(t, answers, standIn, markerFrame)
			if framesCarry(frames, second.EventID) {
				t.Errorf("after the registration at order 7 under a PRIV token answered %d (%s) and %s answered 200, a message on the session's SECOND agent subject reached it (frames %v): the admission still holds SECOND",
					answer.Code, answer.Body.String(), thenRegistration(7, tc.then), frameEvents(frames))
			}
			if len(notOnce) > 0 {
				t.Errorf("after the registration at order 7 under a PRIV token answered %d (%s) and %s answered 200, the marker given back must reach the session once: %s (frames %v)",
					answer.Code, answer.Body.String(), thenRegistration(7, tc.then), strings.Join(notOnce, "; "), frameEvents(frames))
			}
		})
	}
}

// Witness for plan v313 (effect table v6, section 9 item 3) at 6512b8c0. Schedule: on an
// edge listener serving PRIV and SECOND, a session registered at order 6 under a PRIV and SECOND
// token claims SECOND's role SECOND.lead-reviewer. A registration at order 7 under a PRIV token
// reads the session's row from the stream's leader for its decision; right after that read
// (afterOwnLeaderRead) the session claims the role again through POST /v1/roles/set, a new
// write of the claim that records no order. After the registration's 200 the claim must still name
// the session, and a message another session publishes to the role (POST /v1/messages/publish to
// notifications.role.SECOND.lead-reviewer) must reach the session before a marker stored after it.
// At 6512b8c0 the registration's release, after its win, deletes the claim written after its
// decision read. Control: no claim in the window; the registration releases the claim, and a
// message published to the role does not reach the session.
func TestAClaimMadeAgainDuringARegistrationsDecisionReadStandsAfterItsAnswer(t *testing.T) {
	t.Parallel()
	const role = "SECOND.lead-reviewer"
	lane := contracts.RoleSubject("SECOND", "lead-reviewer")
	for _, tc := range []struct {
		name    string
		session string
		reclaim bool
	}{
		{name: "the session claims the role again right after the registration's decision read", session: "ses_claim_again", reclaim: true},
		{name: "control: no claim during the registration", session: "ses_claim_released"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, wide := edgeSessionAt6(t, tc.session, nil)
			claimBody := fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, role)
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", claimBody), http.StatusOK, "the session's claim of "+role)
			first, err := rig.deps.registry.RoleClaim(testwait.Context(t), role)
			if err != nil || first.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v (%v), want %s's", role, first, err, tc.session)
			}
			warmSession(t, rig, standIn, tc.session)
			sender := tc.session + "_sender"
			senderToken := rig.projectsToken(sender, "sender", "SECOND")
			requireStatus(t, rig.subscribe(t, senderToken, sender), http.StatusOK, "the registration of the session that publishes to "+role)
			var again *httptest.ResponseRecorder
			var regranted store.RoleClaim
			var regrantErr error
			if tc.reclaim {
				reclaim := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/roles/set", wide, claimBody)
				afterOwnLeaderRead(t, rig.deps.registry, tc.session, func() {
					again = sendOnRig(rig, reclaim)
					regranted, regrantErr = rig.deps.registry.RoleClaim(context.Background(), role)
				})
			}
			request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", rig.projectsToken(tc.session, "narrow", "PRIV"), orderedRegistration(t, tc.session, 7, "notifications.dispatch.issue.PRIV.PRIV-1.>"))
			answer := sendOnRig(rig, markedOwn(request))
			if tc.reclaim {
				switch {
				case again == nil:
					t.Fatal("UNKNOWN: the registration at order 7 read no row from the stream's leader, so no claim was made after its decision read")
				case again.Code != http.StatusOK:
					t.Fatalf("UNKNOWN: the claim made after the registration's decision read answered %d %s, want 200", again.Code, again.Body.String())
				case regrantErr != nil || regranted.HolderSessionID != tc.session || regranted.Revision <= first.Revision:
					t.Fatalf("UNKNOWN: after the claim made in the window %s's claim reads %+v (%v), want %s's at a revision above %d: the claim was not written again", role, regranted, regrantErr, tc.session, first.Revision)
				}
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 7 under a PRIV token answered %d %s, want 200", answer.Code, answer.Body.String())
			}
			claim, err := rig.deps.registry.RoleClaim(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration: %v", role, err)
			}
			if tc.reclaim && claim.HolderSessionID != tc.session {
				t.Errorf("the registration at order 7 under a PRIV token answered 200 (%s), and %s's claim, written again through POST /v1/roles/set after that registration's decision read (revision %d), then reads %+v: the registration's release deleted a claim written after its decision read",
					answer.Body.String(), role, regranted.Revision, claim)
			}
			if !tc.reclaim && claim.HolderSessionID == tc.session {
				t.Errorf("control: after the registration at order 7 under a PRIV token %s's claim still names %s: %+v", role, tc.session, claim)
			}
			published := rig.call(t, http.MethodPost, senderToken, "/v1/messages/publish",
				fmt.Sprintf(`{"topic":%q,"message":"for the role's holder","source":"agent","source_session":%q}`, lane, sender))
			var sent struct {
				EventID string `json:"event_id"`
			}
			if published.Code == http.StatusOK {
				if err := json.Unmarshal(published.Body.Bytes(), &sent); err != nil || sent.EventID == "" {
					t.Fatalf("UNKNOWN: decode the publish answer %s: %v", published.Body.String(), err)
				}
			}
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			frames := receiveThrough(t, standIn, marker.EventID)
			reached := sent.EventID != "" && framesCarry(frames, sent.EventID)
			if tc.reclaim && !reached {
				t.Errorf("a message to %s, published after the registration at order 7 answered 200 (answered %d %s), did not reach the session before the marker stored after it (frames %v)",
					lane, published.Code, strings.TrimSpace(published.Body.String()), frameEvents(frames))
			}
			if !tc.reclaim && reached {
				t.Errorf("control: a message to %s reached the session after its claim was released (frames %v)", lane, frameEvents(frames))
			}
		})
	}
}

// Witness for plan v313 (effect table v6, section 9 item 1, "after the win") at 6512b8c0.
// Schedule: on an edge listener serving PRIV and SECOND, a session registered at order 6 under a
// PRIV and SECOND token claims SECOND's role. A registration at order 7 under a PRIV token wins its
// row's compare-and-swap, writes its entry (PRIV), and its release of the SECOND claim fails: the
// role bucket refuses the claim's delete (roleDeleteFault). Under v313 it answers a retryable 503
// that does not say the session is not registered here, and leaves the admission found joined with
// the token, PRIV and SECOND. Under main's edge rule (#14291: an edge gives a frame back while the
// session's admission differs from its entry) that admission differs from the entry, so a message on
// the session's SECOND agent subject and a marker, stored after the 503, are each given back to the
// server, at two deliveries or more, and neither is withheld and acknowledged or relayed. Then the
// client retries the same registration at once, or, with no retry, the session's next registration
// (order 8) runs; after its 200 the marker reaches the session once. The SECOND message is that
// registration's to decide: it releases the claim. At 6512b8c0 the admission is settled to the
// token's projects (won) before the release, which equals the entry, so the SECOND message is
// withheld and acknowledged, and the release's refusal says "not registered here". Control: the
// release succeeds.
func TestANumberedRegistrationWhoseReleaseFailsAfterItsWinKeepsTheFoundAdmission(t *testing.T) {
	t.Parallel()
	const role = "legion-second-second-1-reviewer"
	for _, tc := range []struct {
		name    string
		session string
		fails   bool
		then    uint64
	}{
		{name: "the release of the SECOND claim fails after the registration's win, and the client retries at once", session: "ses_release_fails_numbered", fails: true, then: 7},
		{name: "the release of the SECOND claim fails after the registration's win, and the next registration follows with no retry", session: "ses_release_fails_numbered_next", fails: true, then: 8},
		{name: "control: the release of the SECOND claim succeeds", session: "ses_release_succeeds_numbered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, standIn, wide := edgeSessionAt6(t, tc.session, nil)
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, role)), http.StatusOK, "the session's claim of "+role)
			warmSession(t, rig, standIn, tc.session)
			answers := watchRelayAnswers(t, rig, tc.session)
			armed, hits := failRoleDeletes(t, rig.deps.registry, role)
			armed.Store(tc.fails)
			narrow := rig.projectsToken(tc.session, "narrow", "PRIV")
			answer := rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 7, "notifications.dispatch.issue.PRIV.PRIV-1.>"))
			armed.Store(false)
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 7 {
				t.Fatalf("UNKNOWN: after the registration at order 7 (answered %d %s) the leader's row is at order %d (%v), want 7: it did not win", answer.Code, answer.Body.String(), row.InterestOrder, err)
			}
			claim, err := rig.deps.registry.RoleClaim(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration: %v", role, err)
			}
			if !tc.fails {
				if answer.Code != http.StatusOK || claim.HolderSessionID == tc.session {
					t.Fatalf("control: the registration at order 7 answered %d %s and %s's claim reads %+v, want 200 and the claim released", answer.Code, answer.Body.String(), role, claim)
				}
				if reached, frames := secondFrameFirst(t, rig, standIn, tc.session); reached {
					t.Errorf("control: after the registration at order 7 released %s, a message on the session's SECOND agent subject reached it before the marker (frames %v)", role, frameEvents(frames))
				}
				return
			}
			if hits.Load() == 0 || claim.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %d %s) made %d refused deletes of %s's claim, which reads %+v: its release did not fail on that claim", answer.Code, answer.Body.String(), hits.Load(), role, claim)
			}
			if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") == "" {
				t.Errorf("the registration at order 7 whose release of %s failed after its win answered %d with Retry-After %q (%s), want a retryable 503", role, answer.Code, answer.Header().Get("Retry-After"), answer.Body.String())
			}
			if strings.Contains(answer.Body.String(), "not registered here") {
				t.Errorf("the registration at order 7 whose release failed after its win, whose row and entry stand, answered %d %s: it says the session is not registered here", answer.Code, answer.Body.String())
			}
			admitted, _ := rig.deps.consumers.admissions.of(tc.session)
			if !sameProjects(admitted, []string{"PRIV", "SECOND"}) {
				t.Errorf("after the registration at order 7 under a PRIV token failed to release %s (%d), the edge admits %v, want the found admission joined with the token, [PRIV SECOND]: the admission was narrowed to the token's projects though the SECOND claim stands",
					role, answer.Code, admitted)
			}
			second, secondSeq := rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			marker, markerSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			secondFrame := watchedFrame{what: "the message " + second.EventID + " on the session's SECOND agent subject", eventID: second.EventID, seq: secondSeq}
			markerFrame := watchedFrame{what: "the marker " + marker.EventID + " on the session's agent subject", eventID: marker.EventID, seq: markerSeq}
			if reached, notGivenBack := awaitFramesGivenBack(t, answers, standIn, secondFrame, markerFrame); len(reached) > 0 || len(notGivenBack) > 0 {
				t.Errorf("after the registration at order 7 under a PRIV token failed to release %s (%d), the edge must give back the message on the session's SECOND agent subject and the marker stored after it while its admission (%v), the found one joined with the token, differs from the entry, and withhold neither: %s; the session received %v: the admission was narrowed to the token's projects though the SECOND claim stands",
					role, answer.Code, admitted, strings.Join(notGivenBack, "; "), frameEvents(reached))
				return
			}
			then := rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", orderedRegistration(t, tc.session, tc.then, "notifications.dispatch.issue.PRIV.PRIV-1.>"))
			if then.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: %s answered %d %s, want 200", thenRegistration(7, tc.then), then.Code, strings.TrimSpace(then.Body.String()))
			}
			if frames, notOnce := awaitFramesDeliveredOnce(t, answers, standIn, markerFrame); len(notOnce) > 0 {
				t.Errorf("after the registration at order 7 under a PRIV token failed to release %s (%d) and %s answered 200, the marker given back must reach the session once: %s (frames %v)",
					role, answer.Code, thenRegistration(7, tc.then), strings.Join(notOnce, "; "), frameEvents(frames))
			}
		})
	}
}

// Witness for the reviewer's round-2 finding at ec54f65c: on an edge listener, a session
// registered at order 4 follows PRIV-1's comments (A), SECOND's issues (B) and PRIV-2's comments
// under a token that holds PRIV and SECOND. A registration at order 5 whose token holds PRIV alone
// and names A alone passes its first plan; an unsubscribe at order 6 of PRIV-2's comments commits
// right after that plan's leader read, before the registration writes its row, so the second plan
// refuses it 409. The session then follows what the order-4 registration and the unsubscribe left,
// B among it, so B's event, stored after both answers, reaches the session before a marker stored
// after it. Control: the same unsubscribe committed before the registration at order 5 starts,
// which the first plan refuses.
func TestASecondPlanRefusalLeavesTheEdgeAdmissionTheRowStillFollows(t *testing.T) {
	t.Parallel()
	const (
		a     = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		b     = "notifications.dispatch.issue.SECOND.>"
		other = "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"
	)
	for _, tc := range []struct {
		name    string
		session string
		between bool
	}{
		{name: "the unsubscribe commits between the registration's plan and its write", session: "ses_edge_second_plan_between", between: true},
		{name: "control: the unsubscribe commits before the registration", session: "ses_edge_second_plan_before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"})
			token := func(name string, projects ...string) string {
				token := "access-token-of-" + tc.session + "-" + name
				answer := sessionAnswer(tc.session, "outside@example.com", rig.caller.JKT())
				answer.Projects = projects
				rig.broker.Says(token, answer)
				return token
			}
			ordered := func(order uint64, topics ...string) string {
				body, err := json.Marshal(map[string]any{"session_id": tc.session, "self_subscribed": true, "topics": topics,
					"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "interest_order": order})
				if err != nil {
					t.Fatalf("encode the registration at order %d: %v", order, err)
				}
				return string(body)
			}
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			requireStatus(t, rig.call(t, http.MethodPost, token("first", "PRIV", "SECOND"), "/v1/interests/subscribe", ordered(4, a, b, other)),
				http.StatusOK, "the registration at order 4 of A, B and PRIV-2's comments")
			unsubscribe := func() {
				requireStatus(t, rig.call(t, http.MethodPost, token("unsubscribe", "PRIV", "SECOND"), "/v1/interests/unsubscribe",
					fmt.Sprintf(`{"session_id":%q,"topics":[%q],"interest_order":6}`, tc.session, other)), http.StatusOK, "the unsubscribe at order 6 of PRIV-2's comments")
			}
			if tc.between {
				runAfterLeaderRead(t, rig.deps.registry, tc.session, unsubscribe)
			} else {
				unsubscribe()
			}
			requireOrderSuperseded(t, rig.call(t, http.MethodPost, token("narrower", "PRIV"), "/v1/interests/subscribe", ordered(5, a)),
				"the registration at order 5 of A alone, whose token holds PRIV alone", 6)
			replanned := edgeSessionLogLines(rig.harness.logs.String(), "WARN", "listener plans the session's interest again: another writer stored the row", tc.session)
			if tc.between && len(replanned) == 0 {
				t.Fatalf("UNKNOWN: the registration at order 5 planned once, so the unsubscribe did not land between its plan and its write:\n%s", rig.harness.logs.String())
			}
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session)
			if err != nil || !slices.Contains(row.Topics, b) || slices.Contains(row.Topics, other) {
				t.Fatalf("UNKNOWN: after both answers the leader holds %s's row as %v (%v), want it with %s and without %s", tc.session, row.Topics, err, b, other)
			}
			event, _ := rig.storeEvent(t, "notifications.dispatch.issue.SECOND.SECOND-1.comment.created")
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			if first := standIn.receive(t, 1)[0]; first.item.EventID != event.EventID {
				t.Fatalf("the session's first frame after the refused registration at order 5 is %s on %s, want SECOND's event %s: the refused registration left its narrower admission",
					first.item.EventID, first.item.Topic, event.EventID)
			}
			standIn.noneBefore(t, marker)
		})
	}
}

// Witness for plan v310's widening rule at 6512b8c0: on an edge listener, a session registered
// at order 5 for PRIV-1's comments under a token that holds PRIV registers again at order 6 for
// PRIV-1's comments and SECOND's issues under a token that holds PRIV and SECOND. A SECOND event
// stored while that registration runs, between its consumer update and its row write, reaches the
// session by the time a marker stored after the registration's answer does, and is never withheld
// and acknowledged for want of SECOND's admission. Control: the same event stored after the answer.
func TestAWideningRegistrationDeliversANewProjectsFrameStoredDuringItsPass(t *testing.T) {
	t.Parallel()
	const (
		a          = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		b          = "notifications.dispatch.issue.SECOND.>"
		eventTopic = "notifications.dispatch.issue.SECOND.SECOND-1.comment.created"
	)
	for _, tc := range []struct {
		name    string
		session string
		during  bool
	}{
		{name: "the event is stored between the consumer update and the row write", session: "ses_edge_widening_during", during: true},
		{name: "control: the event is stored after the registration's answer", session: "ses_edge_widening_after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV", "SECOND"})
			token := func(name string, projects ...string) string {
				token := "access-token-of-" + tc.session + "-" + name
				answer := sessionAnswer(tc.session, "outside@example.com", rig.caller.JKT())
				answer.Projects = projects
				rig.broker.Says(token, answer)
				return token
			}
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			requireStatus(t, rig.call(t, http.MethodPost, token("first", "PRIV"), "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 5, a)),
				http.StatusOK, "the registration at order 5 of PRIV-1's comments")
			var stored atomic.Pointer[contracts.Envelope]
			if tc.during {
				var armed atomic.Bool
				armed.Store(true)
				rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
					if armed.CompareAndSwap(true, false) {
						runAfterLeaderRead(t, rig.deps.registry, tc.session, func() {
							event, _ := rig.storeEvent(t, eventTopic)
							stored.Store(&event)
						})
					}
					return nil
				})
			}
			requireStatus(t, rig.call(t, http.MethodPost, token("wider", "PRIV", "SECOND"), "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 6, a, b)),
				http.StatusOK, "the registration at order 6 of PRIV-1's comments and SECOND's issues")
			if !tc.during {
				event, _ := rig.storeEvent(t, eventTopic)
				stored.Store(&event)
			}
			event := stored.Load()
			if event == nil {
				t.Fatal("UNKNOWN: the registration at order 6 updated no consumer, or read no row from the leader after it, so no event was stored during its pass")
			}
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			frames := receiveThrough(t, standIn, marker.EventID)
			if !framesCarry(frames, event.EventID) {
				// A frame given back while its project was pending returns after its delay, out of stream
				// order, so it may follow the marker: wait for it past the hold's at most three give-backs.
				more, _ := framesThrough(standIn, event.EventID, 10*time.Second)
				frames = append(frames, more...)
			}
			if !framesCarry(frames, event.EventID) {
				t.Errorf("SECOND's event %s never reached the session (frames %v, through the marker %s and 10s after it)", event.EventID, frameEvents(frames), marker.EventID)
			}
			if got := rig.withheld(t, "project_not_held"); got > 0 {
				t.Errorf(`envoy_edge_github_withheld_total{reason="project_not_held"} = %d after the widening registration, want none: a frame of SECOND was withheld and acknowledged`, got)
			}
		})
	}
}

// edgeSession is the edge rig, token and registration body helpers the design rows
// below share.
type edgeSession struct {
	rig     *edgeRig
	session string
	standIn *sessionStandIn
}

func newOrderEdgeSession(t *testing.T, session string) *edgeSession {
	t.Helper()
	rig := newEdgeRigServing(t, []string{"PRIV", "SECOND", "THIRD"})
	return &edgeSession{rig: rig, session: session, standIn: startSessionStandIn(t, rig.url, session, answerDone)}
}

func (s *edgeSession) token(name string, projects ...string) string {
	token := "access-token-of-" + s.session + "-" + name
	answer := sessionAnswer(s.session, "outside@example.com", s.rig.caller.JKT())
	answer.Projects = projects
	s.rig.broker.Says(token, answer)
	return token
}

func (s *edgeSession) register(t *testing.T, token string, order uint64, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": s.session, "self_subscribed": true, "topics": topics,
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "interest_order": order})
	if err != nil {
		t.Fatalf("encode the registration at order %d: %v", order, err)
	}
	return s.rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(body))
}

// frameWithin waits up to window for the session's next frame and answers nil when none came.
func (s *edgeSession) frameWithin(window time.Duration) *relayedFrame {
	select {
	case frame := <-s.standIn.frames:
		return &frame
	case <-time.After(window):
		return nil
	}
}

// Row for the architect's design point (1) and the reviewer's question (a) at 6512b8c0: the
// session is admitted PRIV alone by a registration at order 6. A stale registration at order 5
// whose token lists PRIV and SECOND widens the admission before its order check refuses it. A
// message on the session's SECOND agent subject stored while that registration reads its plan does
// not reach the session, and neither does one stored after its 409. Control: the same message with
// no stale registration in flight.
func TestAStaleRegistrationLetsNoFrameOfAProjectOnlyItsTokenListsReachTheSession(t *testing.T) {
	t.Parallel()
	const own = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	for _, tc := range []struct {
		name    string
		session string
		stale   bool
	}{
		{name: "a stale registration at order 5 is in flight", session: "ses_stale_window", stale: true},
		{name: "control: no stale registration", session: "ses_stale_window_control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newOrderEdgeSession(t, tc.session)
			second := contracts.AgentSubject("SECOND", tc.session)
			requireStatus(t, s.register(t, s.token("current", "PRIV"), 6, own), http.StatusOK, "the registration at order 6 under a PRIV token")
			before := registrationStoresOf(t, s.rig, tc.session)
			if tc.stale {
				var during atomic.Pointer[relayedFrame]
				var stored atomic.Pointer[contracts.Envelope]
				var inWindow registrationStores
				runAfterLeaderRead(t, s.rig.deps.registry, tc.session, func() {
					inWindow = registrationStoresOf(t, s.rig, tc.session)
					event, _ := s.rig.storeEvent(t, second)
					stored.Store(&event)
					during.Store(s.frameWithin(2 * time.Second))
				})
				requireOrderSuperseded(t, s.register(t, s.token("stale", "PRIV", "SECOND"), 5, own), "the stale registration at order 5 under a PRIV and SECOND token", 6)
				if stored.Load() == nil {
					t.Fatal("UNKNOWN: the stale registration read no row from the leader, so no message was stored while it ran")
				}
				if frame := during.Load(); frame != nil {
					t.Errorf("while the stale registration ran, the session's own delivery subject (which a direct NATS reader subscribes to, as this stand-in does) carried %s on %s (the SECOND message was %s): a frame of a project only the stale token lists",
						frame.item.EventID, frame.item.Topic, stored.Load().EventID)
				}
				requireSameStores(t, "while the stale registration at order 5 read its plan", before, inWindow)
				requireSameStores(t, "after the stale registration at order 5 was refused", before, registrationStoresOf(t, s.rig, tc.session))
			}
			after, _ := s.rig.storeEvent(t, second)
			marker, _ := s.rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			if first := s.standIn.receive(t, 1)[0]; first.item.EventID != marker.EventID {
				t.Fatalf("the session's next frame is %s on %s, want the marker %s (the SECOND message %s should be withheld)", first.item.EventID, first.item.Topic, marker.EventID, after.EventID)
			}
		})
	}
}

// Row for the architect's design point (2) at 6512b8c0: while a stale registration at order
// 5 under a PRIV and SECOND token reads its plan, a role claim under a PRIV and THIRD token admits the
// session. The stale registration's 409 leaves that newer admission standing, so a message on the
// session's THIRD agent subject reaches it before a marker stored after it.
func TestANewerAdmissionDuringAStaleRegistrationStands(t *testing.T) {
	t.Parallel()
	const own = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const session, role = "ses_newer_admission", "legion-priv-priv-1-tester"
	s := newOrderEdgeSession(t, session)
	requireStatus(t, s.register(t, s.token("current", "PRIV"), 6, own), http.StatusOK, "the registration at order 6 under a PRIV token")
	claimed := false
	var newer registrationStores
	runAfterLeaderRead(t, s.rig.deps.registry, session, func() {
		claim := s.rig.call(t, http.MethodPost, s.token("claim", "PRIV", "THIRD"), "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, session, role))
		claimed = claim.Code == http.StatusOK
		if !claimed {
			t.Errorf("UNKNOWN: the role claim under a PRIV and THIRD token answered %d %s, want 200", claim.Code, claim.Body.String())
		}
		newer = registrationStoresOf(t, s.rig, session, role)
	})
	requireOrderSuperseded(t, s.register(t, s.token("stale", "PRIV", "SECOND"), 5, own), "the stale registration at order 5 under a PRIV and SECOND token", 6)
	if !claimed {
		t.Fatal("UNKNOWN: no role claim admitted the session while the stale registration ran")
	}
	requireSameStores(t, "after the stale registration at order 5 was refused", newer, registrationStoresOf(t, s.rig, session, role))
	third, _ := s.rig.storeEvent(t, contracts.AgentSubject("THIRD", session))
	marker, _ := s.rig.storeEvent(t, contracts.LegacyAgentSubject(session))
	if first := s.standIn.receive(t, 1)[0]; first.item.EventID != third.EventID {
		t.Fatalf("the session's next frame is %s on %s, want the THIRD message %s: the stale registration's loss put back the admission it found over the role claim's", first.item.EventID, first.item.Topic, third.EventID)
	}
	s.standIn.noneBefore(t, marker)
}

// Row for the reviewer's second question at 6512b8c0, failed where plan v313 point 1 reaches
// it: the session is admitted PRIV and SECOND by a registration at order 6. A registration at order 7
// under a PRIV token, which narrows the admission and holds no role claim to release, passes its
// decision read, and its row write fails: the server refuses it (the listener answers 400), or it
// fails with a server error (503); only the write that stores order 7 fails. A message on the session's SECOND agent
// subject stored after that failure is withheld: the admission narrowed to the token's projects, as
// v313 point 1 asks after a failure other than a 409 that follows a passing decision read, once the
// release succeeded (here it releases nothing). Under main's edge rule (#14291: an edge gives a frame
// back while the session's admission differs from its entry) the narrowed admission differs from the
// entry at order 6 (PRIV and SECOND), so a marker stored after the SECOND message is given back to the
// server, at two deliveries or more, until the client retries the same registration at once or, with
// no retry, the session's next registration (order 8) runs; after its 200 the marker is the session's
// next frame, once, and the SECOND message reaches the session neither before nor after it.
// Control: the same registration at order 7 succeeds.
func TestAFailedNarrowingRegistrationLeavesNoWiderAdmission(t *testing.T) {
	t.Parallel()
	const own, secondIssues = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created", "notifications.dispatch.issue.SECOND.>"
	for _, tc := range []struct {
		name    string
		session string
		fault   error
		then    uint64
	}{
		{name: "the narrowing registration's row write is refused after its decision read, and the client retries at once", session: "ses_failed_narrowing",
			fault: fmt.Errorf("the server refused the write: %w", bus.ErrRefused), then: 7},
		{name: "the narrowing registration's row write is refused after its decision read, and the next registration follows with no retry", session: "ses_failed_narrowing_next",
			fault: fmt.Errorf("the server refused the write: %w", bus.ErrRefused), then: 8},
		{name: "the narrowing registration's row write fails with a server error after its decision read, and the client retries at once", session: "ses_failed_narrowing_error",
			fault: errors.New("the server failed the write"), then: 7},
		{name: "the narrowing registration's row write fails with a server error after its decision read, and the next registration follows with no retry", session: "ses_failed_narrowing_error_next",
			fault: errors.New("the server failed the write"), then: 8},
		{name: "control: the narrowing registration succeeds", session: "ses_failed_narrowing_control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newOrderEdgeSession(t, tc.session)
			requireStatus(t, s.register(t, s.token("wide", "PRIV", "SECOND"), 6, own, secondIssues), http.StatusOK, "the registration at order 6 under a PRIV and SECOND token")
			fails := tc.fault != nil
			answers := watchRelayAnswers(t, s.rig, tc.session)
			armed, refused := failRowWrites(t, s.rig.deps.registry, tc.session, 7, tc.fault)
			armed.Store(fails)
			narrowToken := s.token("narrow", "PRIV")
			narrow := s.register(t, narrowToken, 7, own)
			armed.Store(false)
			if fails {
				if refused.Load() == 0 {
					t.Fatalf("UNKNOWN: the registration at order 7 (answered %d %s) wrote no row through the interest bucket's handle, so no row write failed", narrow.Code, narrow.Body.String())
				}
				if narrow.Code == http.StatusOK || narrow.Code == http.StatusConflict {
					t.Fatalf("UNKNOWN: the registration at order 7 answered %d with its row write failed, want a failure other than a 409: %s", narrow.Code, narrow.Body.String())
				}
				if row, _, err := s.rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 6 {
					t.Fatalf("UNKNOWN: after the failed row write the leader holds %s's row at order %d (%v), want order 6", tc.session, row.InterestOrder, err)
				}
			}
			if !fails && narrow.Code != http.StatusOK {
				t.Fatalf("the registration at order 7 answered %d %s, want 200", narrow.Code, narrow.Body.String())
			}
			second, _ := s.rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			marker, markerSeq := s.rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			var first relayedFrame
			if fails {
				markerFrame := watchedFrame{what: "the marker " + marker.EventID + " on the session's agent subject", eventID: marker.EventID, seq: markerSeq}
				reached, notGivenBack := awaitFramesGivenBack(t, answers, s.standIn, markerFrame)
				if framesCarry(reached, second.EventID) {
					t.Fatalf("after the registration at order 7 answered %d, the SECOND message %s reached the session before %s (frames %v), want it withheld",
						narrow.Code, second.EventID, thenRegistration(7, tc.then), frameEvents(reached))
				}
				if len(reached) > 0 || len(notGivenBack) > 0 {
					t.Fatalf("after the registration at order 7 answered %d, the edge must give back the marker stored after the SECOND message while the narrowed admission differs from the entry at order 6: %s; the session received %v",
						narrow.Code, strings.Join(notGivenBack, "; "), frameEvents(reached))
				}
				then := s.register(t, narrowToken, tc.then, own)
				if then.Code != http.StatusOK {
					t.Fatalf("UNKNOWN: %s answered %d %s, want 200", thenRegistration(7, tc.then), then.Code, strings.TrimSpace(then.Body.String()))
				}
				frames, notOnce := awaitFramesDeliveredOnce(t, answers, s.standIn, markerFrame)
				if framesCarry(frames, second.EventID) || len(notOnce) > 0 {
					t.Fatalf("after the registration at order 7 answered %d and %s answered 200, the session's frames are %v, want the marker %s once and the SECOND message %s withheld: %s",
						narrow.Code, thenRegistration(7, tc.then), frameEvents(frames), marker.EventID, second.EventID, strings.Join(notOnce, "; "))
				}
				first = frames[0]
			} else {
				first = s.standIn.receive(t, 1)[0]
			}
			if first.item.EventID != marker.EventID {
				t.Fatalf("after the registration at order 7 answered %d, the session's next frame is %s on %s, want the marker %s (the SECOND message %s withheld)",
					narrow.Code, first.item.EventID, first.item.Topic, marker.EventID, second.EventID)
			}
			testwait.Eventually(t, fmt.Sprintf(`the SECOND message %s to be withheld and acknowledged (envoy_edge_github_withheld_total{reason="project_not_held"} at 1 or more)`, second.EventID), func() bool {
				return s.rig.withheld(t, "project_not_held") >= 1
			})
		})
	}
}

// rowWriteFault fails with fault, while armed, each write of key's interest record whose
// value names order, through the bucket's JetStream handle: the row write a registration makes
// (putInterestAt, UpdateWithin) and a create or put of the same row. Every other write goes to the
// handle it wraps.
type rowWriteFault struct {
	jetstream.KeyValue
	key   string
	order []byte
	fault error
	armed *atomic.Bool
	hits  *atomic.Int32
}

func (kv rowWriteFault) refusal(key string, value []byte) error {
	if key != kv.key || !bytes.Contains(value, kv.order) || !kv.armed.Load() {
		return nil
	}
	kv.hits.Add(1)
	return fmt.Errorf("write %s's interest record: %w", key, kv.fault)
}

func (kv rowWriteFault) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := kv.refusal(key, value); err != nil {
		return 0, err
	}
	return kv.KeyValue.Update(ctx, key, value, revision)
}

func (kv rowWriteFault) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := kv.refusal(key, value); err != nil {
		return 0, err
	}
	return kv.KeyValue.Create(ctx, key, value, opts...)
}

func (kv rowWriteFault) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := kv.refusal(key, value); err != nil {
		return 0, err
	}
	return kv.KeyValue.Put(ctx, key, value)
}

// failRowWrites installs rowWriteFault on registry's handle of the interest bucket for
// sessionID's row at order with fault, disarmed, and answers its switch and the count of writes it
// failed.
func failRowWrites(t *testing.T, registry *store.Registry, sessionID string, order uint64, fault error) (*atomic.Bool, *atomic.Int32) {
	t.Helper()
	armed, hits := new(atomic.Bool), new(atomic.Int32)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(current.Legacy(), rowWriteFault{KeyValue: current.WatchHandle(), key: sessionID, order: []byte(fmt.Sprintf(`"interest_order":%d`, order)), fault: fault, armed: armed, hits: hits}, current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return armed, hits
}

// registrationStores is what a registration can change for its session, read from the stores a client
// or a relay sees: the interest row as the bucket's leader holds it, the edge admission the relay
// judges frames by, the session consumer's filter, the holders of the named roles, the credential the
// session's entry records as the bucket's leader holds it, and the known-session record where the rig
// keeps one. The witnesses compare it across a refused numbered call: such a call must leave it as if
// the call never arrived, and a newer call's effects must all stand.
type registrationStores struct {
	Row               []string
	Order             uint64
	Admitted          bool
	Projects          []string
	Filter            []string
	Holders           map[string]string
	EntryProjects     []string
	EntryRefused      []string
	EntryAdmission    string
	Known             bool
	KnownRow          []string
	Principal         string
	PrincipalRecorded bool
}

func registrationStoresOf(t *testing.T, rig *edgeRig, session string, roles ...string) registrationStores {
	t.Helper()
	ctx := testwait.Context(t)
	var s registrationStores
	row, _, err := rig.deps.registry.FromLeader(ctx, session)
	if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read %s's interest row from the leader: %v", session, err)
	}
	s.Row, s.Order = slices.Sorted(slices.Values(row.Topics)), row.InterestOrder
	projects, admitted := rig.deps.consumers.admissions.of(session)
	s.Admitted, s.Projects = admitted, slices.Sorted(slices.Values(projects))
	info, err := rig.consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", session, err)
	}
	s.Filter = slices.Sorted(slices.Values(info.Config.FilterSubjects))
	s.Holders = map[string]string{}
	for _, role := range roles {
		claim, err := rig.deps.registry.RoleClaimFromLeader(ctx, role)
		if err != nil {
			t.Fatalf("read %s's claim from the leader: %v", role, err)
		}
		s.Holders[role] = claim.HolderSessionID
	}
	entry, found, err := rig.deps.sessions.StoredByWriter(ctx, session)
	if err != nil {
		t.Fatalf("read %s's entry from the leader: %v", session, err)
	}
	if found {
		s.EntryProjects, s.EntryRefused, s.EntryAdmission = slices.Sorted(slices.Values(entry.Projects)), slices.Sorted(slices.Values(entry.RefusedProjects)), entry.AdmissionToken
	}
	if rig.deps.known != nil {
		if record, ok := rig.deps.known.Get(session); ok {
			s.Known, s.KnownRow, s.Principal, s.PrincipalRecorded = true, slices.Sorted(slices.Values(record.Topics)), record.Principal, record.PrincipalRecorded
		}
	}
	return s
}

func requireSameStores(t *testing.T, what string, want, got registrationStores) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%s: the session's stores changed\n want %+v\n  got %+v", what, want, got)
	}
}

func orderedRegistrationBody(session string, order uint64, topics ...string) string {
	body, _ := json.Marshal(map[string]any{"session_id": session, "self_subscribed": true, "topics": topics,
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "interest_order": order})
	return string(body)
}

// A registration at order 5 under an INFRA token that names a topic of the private project PRIV is
// refused for that topic. While it reads the session's stored order from the leader (order 4, so its
// order check passes), a newer registration at order 6 under an INFRA and PRIV token stores a PRIV
// topic and claims a PRIV role. The refused registration must leave the newer registration's topic,
// claim, admission, filter, entry credential and known-session record as they stood, and answer
// 409. The newer registration and claim go through a second edge listener over the same bus, as a
// newer process of the session would, so the witness still runs when the refusal holds the first
// listener's registration lock. Control: the newer registration and claim land before the refused
// registration reads its order, which then answers 409.
func TestAPrivateTopicRefusalLeavesANewerRegistrationsTopicAndClaim(t *testing.T) {
	t.Parallel()
	const own = "notifications.dispatch.issue.INFRA.INFRA-3.comment.created"
	for _, tc := range []struct {
		name     string
		session  string
		inWindow bool
	}{
		{name: "the newer registration and claim land while the refused registration reads its order", session: "ses_private_drop_window", inWindow: true},
		{name: "control: the newer registration and claim land before the refused registration", session: "ses_private_drop_control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.makePrivate(t, "PRIV")
			other := otherEdgeListener(t, rig.edgeRig)
			other.deps.known = openKnownSessionsOn(t, other.harness.client.Conn, time.Now)
			token := func(name string, projects ...string) string {
				token := "access-token-of-" + tc.session + "-" + name
				answer := sessionAnswer(tc.session, "outside@example.com", rig.caller.JKT())
				answer.Projects = projects
				rig.broker.Says(token, answer)
				return token
			}
			infra := token("infra", "INFRA")
			requireStatus(t, rig.call(t, http.MethodPost, infra, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 4, own)), http.StatusOK, "the registration at order 4 under an INFRA token")
			var want registrationStores
			ran, newerFailed := false, ""
			newer := func() {
				both := token("both", "INFRA", "PRIV")
				if registered := other.call(t, http.MethodPost, both, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 6, own, privTopic)); registered.Code != http.StatusOK {
					newerFailed = fmt.Sprintf("the newer registration at order 6 through the second listener answered %d %s", registered.Code, registered.Body.String())
					return
				}
				if claimed := other.call(t, http.MethodPost, both, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, privRole)); claimed.Code != http.StatusOK {
					newerFailed = fmt.Sprintf("the newer claim of %s through the second listener answered %d %s", privRole, claimed.Code, claimed.Body.String())
					return
				}
				for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
					if record, ok := rig.deps.known.Get(tc.session); ok && slices.Contains(record.Topics, privTopic) {
						break
					}
					if time.Now().After(deadline) {
						newerFailed = "the first listener's copy of the known-session record did not name " + privTopic + " within 10s"
						return
					}
				}
				want, ran = registrationStoresOf(t, rig.edgeRig, tc.session, privRole), true
			}
			if tc.inWindow {
				runAfterLeaderRead(t, rig.deps.registry, tc.session, newer)
			} else {
				newer()
			}
			refused := rig.call(t, http.MethodPost, infra, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 5, own, privTopic))
			answer := fmt.Sprintf("%d %s", refused.Code, strings.TrimSpace(refused.Body.String()))
			if newerFailed != "" {
				t.Fatalf("UNKNOWN: %s (the registration at order 5 answered %s)", newerFailed, answer)
			}
			if !ran {
				t.Fatalf("UNKNOWN: the registration at order 5 (answered %s) read no row from the leader, so the newer registration never ran in its window", answer)
			}
			if refused.Code == http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 5 naming %s under an INFRA token was applied: %s", privTopic, answer)
			}
			requireOrderSuperseded(t, refused, "the registration at order 5 naming "+privTopic+" under an INFRA token", 6)
			if !slices.Contains(want.Row, privTopic) || want.Holders[privRole] != tc.session {
				t.Fatalf("UNKNOWN: the newer registration and claim left %+v, want %s stored and %s held by %s", want, privTopic, privRole, tc.session)
			}
			requireSameStores(t, "after the registration at order 5 was answered "+answer, want, registrationStoresOf(t, rig.edgeRig, tc.session, privRole))
		})
	}
}

// beforeOwnLeaderReadKV runs before once, right before the nth read of key's session entry from the
// stream's leader that a request markedOwn marked makes.
type beforeOwnLeaderReadKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	key    string
	nth    int32
	reads  *atomic.Int32
	before func()
}

func (kv beforeOwnLeaderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key && ctx.Value(ownRequestKey{}) != nil && kv.reads.Add(1) == kv.nth {
		kv.before()
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func beforeOwnEntryLeaderRead(t *testing.T, sessions *session.SessionRegistry, sessionID string, nth int32, before func()) {
	t.Helper()
	var base bus.KeyValue
	swapWatcherHandle(t, sessions, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(beforeOwnLeaderReadKV{KeyValue: current.Legacy(), leader: current, key: sessionID, nth: nth, reads: &atomic.Int32{}, before: before}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapWatcherHandle(t, sessions, func(bus.KeyValue) bus.KeyValue { return base })
	})
}

// On an edge listener serving PRIV, SECOND and THIRD, a session registered at order 4 under a PRIV
// token. A registration under a PRIV token that names SECOND's issues is refused for that topic. A
// newer registration at order 6 under a PRIV and SECOND token that follows SECOND's issues goes
// through another replica of the edge: before the refused registration starts, right before it reads
// the session's credential from the bucket's leader, or right before the read that its narrowing of
// that credential writes over. A refused registration at order 5 must then leave every store the
// newer registration wrote as it stood, its entry credential among them. It answers 409 where the
// newer registration's row was stored before its second decision read; where the newer registration
// lands only after that read, the refusal was current when it decided, answers 403, and its narrowing,
// fenced on the credential it read, writes nothing over the newer one. Control: the refused
// registration is at order 7, after the newer one, and narrows the session's entry to its token's
// projects, PRIV, as a refusal does.
func TestAStaleEdgeTopicRefusalLeavesANewerRegistrationsEntry(t *testing.T) {
	t.Parallel()
	const own, secondIssues = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created", "notifications.dispatch.issue.SECOND.>"
	for _, tc := range []struct {
		name    string
		session string
		order   uint64
		before  int32
		status  int
	}{
		{name: "the newer registration lands right before the refused registration reads the session's credential", session: "ses_edge_refusal_window", order: 5, before: 1, status: http.StatusConflict},
		{name: "the newer registration lands right before the refused registration's narrowing reads the entry it writes over", session: "ses_edge_refusal_narrowing", order: 5, before: 2, status: http.StatusForbidden},
		{name: "the newer registration lands before the refused registration", session: "ses_edge_refusal_before", order: 5, status: http.StatusConflict},
		{name: "control: the refused registration is newer than the one that widened the entry", session: "ses_edge_refusal_current", order: 7, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newOrderEdgeSession(t, tc.session)
			s.rig.deps.known = openKnownSessionsOn(t, s.rig.harness.client.Conn, time.Now)
			other := otherEdgeListener(t, s.rig)
			other.deps.known = openKnownSessionsOn(t, other.harness.client.Conn, time.Now)
			requireStatus(t, s.register(t, s.token("current", "PRIV"), 4, own), http.StatusOK, "the registration at order 4 under a PRIV token")
			var want registrationStores
			ran, newerFailed := false, ""
			newer := func() {
				if registered := other.call(t, http.MethodPost, s.token("wide", "PRIV", "SECOND"), "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 6, own, secondIssues)); registered.Code != http.StatusOK {
					newerFailed = fmt.Sprintf("the newer registration at order 6 through the other replica answered %d %s", registered.Code, registered.Body.String())
					return
				}
				want, ran = registrationStoresOf(t, s.rig, tc.session), true
			}
			if tc.before > 0 {
				beforeOwnEntryLeaderRead(t, s.rig.deps.sessions, tc.session, tc.before, newer)
			} else {
				newer()
			}
			request := brokerTokenRequest(t, s.rig.caller, http.MethodPost, "/v1/interests/subscribe", s.token("refused", "PRIV"), orderedRegistrationBody(tc.session, tc.order, own, secondIssues))
			refused := sendOnRig(s.rig, markedOwn(request))
			answer := fmt.Sprintf("%d %s", refused.Code, strings.TrimSpace(refused.Body.String()))
			switch {
			case newerFailed != "":
				t.Fatalf("UNKNOWN: %s (the refused registration at order %d answered %s)", newerFailed, tc.order, answer)
			case !ran:
				t.Fatalf("UNKNOWN: the registration at order %d (answered %s) read no credential of the session from the leader, so the newer registration never ran in its window", tc.order, answer)
			case refused.Code == http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order %d naming %s under a PRIV token was applied: %s", tc.order, secondIssues, answer)
			case !slices.Equal(want.EntryProjects, []string{"PRIV", "SECOND"}):
				t.Fatalf("UNKNOWN: the newer registration left the entry naming %v, want PRIV and SECOND", want.EntryProjects)
			}
			if tc.order > 6 {
				requireStatus(t, refused, http.StatusForbidden, "the refused registration at order 7")
				if entry, _, err := s.rig.deps.sessions.StoredByWriter(testwait.Context(t), tc.session); err != nil || !slices.Equal(entry.Projects, []string{"PRIV"}) {
					t.Errorf("control: after the refused registration at order 7 under a PRIV token answered %s, the session's entry names %v (%v), want PRIV alone", answer, entry.Projects, err)
				}
				return
			}
			requireSameStores(t, "after the refused registration at order 5 answered "+answer, want, registrationStoresOf(t, s.rig, tc.session))
			if refused.Code != tc.status || tc.status == http.StatusConflict && !strings.Contains(refused.Body.String(), orderSupersededReason) {
				t.Errorf("the refused registration at order 5 under a PRIV token naming %s answered %s, want %d", secondIssues, answer, tc.status)
			}
		})
	}
}

// Witness for the reviewer's round-3 finding 5 at 6512b8c0: a session registered at order 6
// by one person's token holds that person as its known-session record's principal. A stale
// registration at order 5 by another person's token for the same session is refused 409, and must
// leave the record's principal as it stood: at 6512b8c0 the record is cleared of a principal that
// names another before any order check, and the 409 skips the write that would have replaced it.
// Control: the stale registration at order 5 by the same person's token.
func TestARefusedRegistrationByAnotherPersonLeavesThePrincipal(t *testing.T) {
	t.Parallel()
	const own = "notifications.dispatch.issue.INFRA.INFRA-5.comment.created"
	for _, tc := range []struct {
		name    string
		session string
		person  string
	}{
		{name: "the stale registration is another person's", session: "ses_principal_other", person: "another@example.com"},
		{name: "control: the stale registration is the same person's", session: "ses_principal_same", person: "outside@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			requireStatus(t, rig.call(t, http.MethodPost, rig.personToken(tc.session, "INFRA"), "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 6, own)), http.StatusOK, "the registration at order 6 by outside@example.com")
			want := registrationStoresOf(t, rig.edgeRig, tc.session)
			if !want.Known || want.Principal == "" || !want.PrincipalRecorded {
				t.Fatalf("UNKNOWN: the registration at order 6 recorded no principal: %+v", want)
			}
			stale := "access-token-of-" + tc.session + "-" + tc.person
			answer := sessionAnswer(tc.session, tc.person, rig.caller.JKT())
			answer.Projects = []string{"INFRA"}
			rig.broker.Says(stale, answer)
			refused := rig.call(t, http.MethodPost, stale, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 5, own))
			requireOrderSuperseded(t, refused, "the stale registration at order 5 by "+tc.person, 6)
			requireSameStores(t, "after the stale registration at order 5 by "+tc.person+" was refused", want, registrationStoresOf(t, rig.edgeRig, tc.session))
		})
	}
}

// stopInterestWatch stops the registry's watch of the interest bucket and nothing else, as
// stopRoleWatch stops its watch of the role claims: the copy of the rows keeps what it held and stays
// servable. The registry's own writes still land in it, and so does each row the registry reads from
// the bucket or its stream's leader, so it lags every row another listener writes after this call
// until this registry reads that row (holdSessionConsumerLock keeps the listener's own reads off it).
func stopInterestWatch(registry *store.Registry) {
	field := reflect.ValueOf(registry).Elem().FieldByName("watcher")
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher).Stop()
}

// stopSessionWatch stops the session registry's watch of the session entries, as stopInterestWatch
// stops a registry's watch of the rows: its copy keeps what it held, takes the registry's own writes
// and every entry it reads from the bucket, and lags every entry another listener writes.
func stopSessionWatch(sessions *session.SessionRegistry) {
	field := reflect.ValueOf(sessions).Elem().FieldByName("watcher")
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher).Stop()
}

// holdSessionConsumerLock takes rig's lock of sessionID's consumer calls (sessionDelivery.locks)
// and answers its release, which runs once, and at the latest when the test ends. Each read of the
// session's interest row that the listener makes on its own after a registration is answered is
// made under that lock: the relay's restart and the settle of its filter (sessionRelays.restart), a
// detached consumer create's landing and its repair (sessionDelivery.land), a filter write
// (storedFilterWrite). Each stores the row it read in the registry's copy (readInterest in
// internal/store). While the test holds the lock, no such read reaches the row: a read under way
// when the lock is taken has finished, and one asked for later waits for the release. A
// registration takes the lock only after its decision read (registerUnchanged, registerPass), so a
// release made inside that read (afterOwnLeaderRead) holds nothing the registration waits for.
func holdSessionConsumerLock(t *testing.T, rig *edgeRig, sessionID string) func() {
	t.Helper()
	unlock, err := rig.deps.consumers.locks.lockWithin(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("UNKNOWN: the lock of %s's consumer calls was not free within the wait bound: %v", sessionID, err)
	}
	release := sync.OnceFunc(unlock)
	t.Cleanup(release)
	return release
}

// roleDeleteHook runs before once, right before the first delete of key's role claim record
// that goes through it (the write a release makes, releaseReadRoleClaim), and then sends that delete
// as it was asked, at the revision it names. It counts each delete of key it sends. Every other call
// goes to the handle it wraps.
type roleDeleteHook struct {
	natsgo.KeyValue
	base   bus.KeyValue
	key    string
	armed  *atomic.Bool
	hits   *atomic.Int32
	before func()
}

func (kv roleDeleteHook) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	if key == kv.key {
		kv.hits.Add(1)
		if kv.armed.CompareAndSwap(true, false) {
			kv.before()
		}
	}
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

// beforeRoleDelete installs roleDeleteHook on registry's handle of the role claim bucket
// for role, so before runs right before the registry's first delete of role's claim, and answers the
// count of deletes of that claim the registry sent.
func beforeRoleDelete(t *testing.T, registry *store.Registry, role string, before func()) *atomic.Int32 {
	t.Helper()
	armed, hits := &atomic.Bool{}, &atomic.Int32{}
	armed.Store(true)
	var base bus.KeyValue
	swapRegistryRoleHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(roleDeleteHook{KeyValue: current.Legacy(), base: current, key: role, armed: armed, hits: hits, before: before}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryRoleHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return hits
}

// Witness for planted faults 01, 18 and 02: the fence of a numbered
// registration's role release (RoleClaim.releasableAt) and the order a renewal records on the claim
// it renews (S29). Schedule: on an edge listener L serving INFRA and PRIV, a session registered at
// order 3 under an INFRA and PRIV token claims INFRA's role through L. A registration at order 5
// under a PRIV token through L (R5) reads the claim into its release's snapshot at its decision
// read, wins its row and its entry, and its release sends the claim's delete at the revision the
// snapshot read. Right before that delete (beforeRoleDelete) a registration through another
// replica of the edge renews the claim, so the delete finds the claim moved, and the release judges
// the claim it reads again by the order the renewal recorded on it. A renewal by a registration at
// order 6 under an INFRA and PRIV token records 6: a newer registration relies on the claim, so it
// must stand (fault 01, which releases at any revision, deletes it). A renewal by a registration
// with no order records none: an unknown order is never order 0, so the claim must stand (faults 01
// and 18 delete it). A renewal by a registration at order 4 under an INFRA and PRIV token, which
// won its row and its entry before R5's decision read and was held right before its renewal
// (afterRegistrationUnlock), records 4: R5 is the newer call, so its release must free the claim
// (fault 02 records no order and leaves the claim standing, so the session keeps a role of a
// project R5's token does not list). Each renewal must move the claim past the revision it held when
// R5 wrote its row (afterRowWrite), or the case is UNKNOWN: a renewal that landed before R5's
// decision read moves nothing the release judges. Control: nothing renews the claim, and R5's
// release frees it at the revision its snapshot read.
func TestALateReleaseJudgesAClaimRenewedAfterItsDecisionReadByTheOrderTheRenewalRecorded(t *testing.T) {
	t.Parallel()
	const privIssues, infraRole = "notifications.dispatch.issue.PRIV.>", "legion-infra-infra-9-reviewer"
	for _, tc := range []struct {
		name    string
		session string
		renewal string
		order   uint64
		stands  bool
	}{
		{name: "a registration at order 6 through the other replica renews the claim right before the release's delete", session: "ses_late_release_newer", renewal: "newer", order: 6, stands: true},
		{name: "a registration with no order through the other replica renews the claim right before the release's delete", session: "ses_late_release_unordered", renewal: "unordered", stands: true},
		{name: "a registration at order 4 that won before the decision read renews the claim right before the release's delete", session: "ses_late_release_older", renewal: "older", order: 4},
		{name: "control: nothing renews the claim before the release's delete", session: "ses_late_release_control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			other := otherEdgeListener(t, rig)
			rig.deps.registrationBudget, other.deps.registrationBudget = listenerWaitBound(t), listenerWaitBound(t)
			wide := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 3, privIssues)),
				http.StatusOK, "the registration at order 3 under an INFRA and PRIV token")
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, infraRole)),
				http.StatusOK, "the claim of "+infraRole)
			first, err := other.deps.registry.RoleClaimFromLeader(testwait.Context(t), infraRole)
			if err != nil || first.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v (%v), want %s's", infraRole, first, err, tc.session)
			}
			testwait.Eventually(t, "both replicas' role copies to name "+tc.session+"'s claim of "+infraRole, func() bool {
				here, hereErr := rig.deps.registry.RolesHeldBy(tc.session)
				there, thereErr := other.deps.registry.RolesHeldBy(tc.session)
				return hereErr == nil && thereErr == nil && slices.Contains(here, infraRole) && slices.Contains(there, infraRole)
			})
			var renewal *http.Request
			switch tc.renewal {
			case "newer", "older":
				renewal = brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", wide, orderedRegistration(t, tc.session, tc.order, privIssues))
			case "unordered":
				renewal = brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", wide, consumerRegistration(tc.session, "epoch-1", privIssues))
			}
			renew := func() *httptest.ResponseRecorder { return sendOnRig(other, renewal) }
			if tc.renewal == "older" {
				reached, resume := make(chan struct{}), make(chan struct{})
				resumeOlder := sync.OnceFunc(func() { close(resume) })
				t.Cleanup(resumeOlder)
				var held atomic.Bool
				other.deps.afterRegistrationUnlock = func(sessionID string) {
					if sessionID == tc.session && held.CompareAndSwap(false, true) {
						close(reached)
						<-resume
					}
				}
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- sendOnRig(other, renewal) }()
				select {
				case <-reached:
				case answer := <-answered:
					t.Fatalf("UNKNOWN: the registration at order 4 through the other replica answered %d %s before it was held after its win", answer.Code, answer.Body.String())
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("UNKNOWN: the registration at order 4 through the other replica reached no point after its win within %s", listenerWaitBound(t))
				}
				if row, _, err := other.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 4 {
					t.Fatalf("UNKNOWN: while the registration at order 4 is held after its win the leader holds %s's row at order %d (%v), want 4", tc.session, row.InterestOrder, err)
				}
				renew = func() *httptest.ResponseRecorder {
					resumeOlder()
					select {
					case answer := <-answered:
						return answer
					case <-time.After(listenerWaitBound(t)):
						return nil
					}
				}
			}
			var renewed *httptest.ResponseRecorder
			var renewedClaim store.RoleClaim
			var renewedErr error
			hits := beforeRoleDelete(t, rig.deps.registry, infraRole, func() {
				if renewal == nil {
					return
				}
				renewed = renew()
				renewedClaim, renewedErr = other.deps.registry.RoleClaimFromLeader(context.Background(), infraRole)
			})
			var atRowWrite store.RoleClaim
			var atRowWriteErr error
			wrote := false
			afterRowWrite(t, rig.deps.registry, tc.session, 5, func() {
				wrote = true
				atRowWrite, atRowWriteErr = other.deps.registry.RoleClaimFromLeader(context.Background(), infraRole)
			})
			answer := rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "narrow", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 5, privIssues))
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			switch {
			case !wrote:
				t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token (answered %s) wrote no row at order 5 through L, so it never reached its release", outcome)
			case atRowWriteErr != nil || atRowWrite.HolderSessionID != tc.session:
				t.Fatalf("UNKNOWN: when the registration at order 5 wrote its row %s's claim read %+v (%v), want %s's", infraRole, atRowWrite, atRowWriteErr, tc.session)
			case hits.Load() == 0:
				t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token (answered %s) sent no delete of %s's claim, so its release judged no claim", outcome, infraRole)
			case strings.Contains(answer.Body.String(), string(refusedEdgeReleaseFailed)):
				t.Fatalf("UNKNOWN: the release of the registration at order 5 failed (answered %s), so it decided nothing about the claim", outcome)
			}
			moved := "nothing renewed the claim"
			if renewal != nil {
				switch {
				case renewed == nil:
					t.Fatalf("UNKNOWN: the %s registration through the other replica gave no answer within %s", tc.renewal, listenerWaitBound(t))
				case renewed.Code != http.StatusOK:
					t.Fatalf("UNKNOWN: the %s registration through the other replica answered %d %s, want 200", tc.renewal, renewed.Code, renewed.Body.String())
				case renewedErr != nil || renewedClaim.HolderSessionID != tc.session || renewedClaim.Revision <= atRowWrite.Revision:
					t.Fatalf("UNKNOWN: after the %s registration through the other replica %s's claim reads %+v (%v), want %s's above revision %d, where it stood when the registration at order 5 wrote its row: no renewal moved it between that row write and the release's delete",
						tc.renewal, infraRole, renewedClaim, renewedErr, tc.session, atRowWrite.Revision)
				}
				recorded, known := renewedClaim.RecordedOrder()
				moved = fmt.Sprintf("the %s registration through the other replica renewed the claim, which stood at revision %d after the claim and at %d when the registration at order 5 wrote its row, to revision %d, recording order %d (known %t)",
					tc.renewal, first.Revision, atRowWrite.Revision, renewedClaim.Revision, recorded, known)
			}
			t.Log(moved)
			claim, err := other.deps.registry.RoleClaimFromLeader(testwait.Context(t), infraRole)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration at order 5: %v", infraRole, err)
			}
			switch {
			case tc.stands && claim.HolderSessionID != tc.session:
				t.Errorf("the registration at order 5 under a PRIV token answered %s; %s after its decision read; %s's claim then reads %+v: its late release deleted a claim it may not judge by the revision its snapshot read",
					outcome, moved, infraRole, claim)
			case !tc.stands && claim.HolderSessionID == tc.session && tc.renewal == "":
				t.Errorf("control: the registration at order 5 under a PRIV token answered %s, and %s's claim, which nothing renewed after its decision read, still names %s: %+v",
					outcome, infraRole, tc.session, claim)
			case !tc.stands && claim.HolderSessionID == tc.session:
				t.Errorf("the registration at order 5 under a PRIV token answered %s; %s after its decision read; %s's claim still names %s (%+v): the release of the newest registration left standing a claim only an older registration relied on, so the session holds a role of a project its token does not list",
					outcome, moved, infraRole, tc.session, claim)
			}
		})
	}
}

// Witness for planted fault 11 (S23: the session entry's interest
// order fence, SessionRegistry.PutWithin). Schedule: on an edge listener L serving INFRA and PRIV, a
// session registered at order 4 under an INFRA and PRIV token registers through L at order 5 under
// a PRIV token (R5). Right after R5's row write lands at the server (afterRowWrite: after its row's
// compare-and-swap, before its entry write), a registration at order 6 under an INFRA and PRIV token
// goes through another replica of the edge and writes its row and its entry. R5's entry write then
// finds an entry at order 6: R5 must be refused 409 with stored order 6, and the session's entry
// must still name the newer registration's projects, INFRA and PRIV. Fault 11 lets R5's entry
// replace the newer one with an entry naming PRIV alone, and R5 answers 200. Control: no newer
// registration; R5 answers 200 and its entry names PRIV at order 5.
func TestAnOlderWinnersEntryWriteLeavesANewerWinnersSessionEntry(t *testing.T) {
	t.Parallel()
	const privIssues, infraIssues = "notifications.dispatch.issue.PRIV.>", "notifications.dispatch.issue.INFRA.>"
	for _, tc := range []struct {
		name    string
		session string
		newer   bool
	}{
		{name: "a newer registration writes its row and entry through the other replica right after the older one's row write", session: "ses_entry_newer_winner", newer: true},
		{name: "control: no newer registration", session: "ses_entry_no_newer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			other := otherEdgeListener(t, rig)
			rig.deps.registrationBudget = listenerWaitBound(t)
			wide := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV")
			requireStatus(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssues)),
				http.StatusOK, "the registration at order 4 under an INFRA and PRIV token")
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			narrow, body := rig.projectsToken(tc.session, "narrow", "PRIV"), orderedRegistration(t, tc.session, 5, privIssues)
			var older *httptest.ResponseRecorder
			if tc.newer {
				newer := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", wide, orderedRegistration(t, tc.session, 6, privIssues, infraIssues))
				reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, narrow, body)
				awaitHold(t, reached, answered, "the registration at order 5 under a PRIV token")
				if registered := sendOnRig(other, newer); registered.Code != http.StatusOK {
					t.Fatalf("UNKNOWN: the registration at order 6 through the other replica answered %d %s, want 200", registered.Code, registered.Body.String())
				}
				release()
				older = testwait.Receive(t, "the answer of the registration at order 5", answered)
			} else {
				older = rig.call(t, http.MethodPost, narrow, "/v1/interests/subscribe", body)
			}
			entry, err := rig.deps.sessions.RefreshFromLeader(testwait.Context(t), tc.session)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's entry from the leader: %v", tc.session, err)
			}
			projects := slices.Sorted(slices.Values(entry.Projects))
			answer := fmt.Sprintf("%d %s", older.Code, strings.TrimSpace(older.Body.String()))
			if !tc.newer {
				if older.Code != http.StatusOK || !slices.Equal(projects, []string{"PRIV"}) || entry.InterestOrder != 5 {
					t.Errorf("control: the registration at order 5 under a PRIV token answered %s and the session's entry names projects %v at order %d, want 200 and PRIV at order 5", answer, projects, entry.InterestOrder)
				}
				return
			}
			var refusal struct {
				Reason      string `json:"reason"`
				StoredOrder uint64 `json:"stored_order"`
			}
			_ = json.Unmarshal(older.Body.Bytes(), &refusal)
			if older.Code != http.StatusConflict || refusal.Reason != orderSupersededReason || refusal.StoredOrder != 6 {
				t.Errorf("the registration at order 5 under a PRIV token, whose entry write came after the registration at order 6 wrote its entry, answered %s, want 409 %s naming stored_order 6",
					answer, orderSupersededReason)
			}
			if !slices.Equal(projects, []string{"INFRA", "PRIV"}) {
				t.Errorf("after the registration at order 5 under a PRIV token answered %s, the session's entry names projects %v at order %d, want the registration at order 6's INFRA and PRIV: the older registration's entry write replaced the newer one's",
					answer, projects, entry.InterestOrder)
			}
		})
	}
}

// A numbered unsubscribe of a role lane that a newer registration overtakes right after its
// decision read is refused, and leaves the claim as the newer registration left it. Schedule: on one
// listener, a session registered at order 5 follows A and claims a role, whose lane its row then
// holds. An unsubscribe of that lane at order 6 reads the row from the stream's leader and passes its
// order check; right after that read (afterOwnLeaderRead) a registration at order 7 lands, which
// writes the row at order 7 and renews the claim, recording order 7 on it. The unsubscribe must answer
// 409 with stored order 7, and the claim must still name the session and not be handed back, since
// the newer registration relies on it. Three fences each give that result here: the order-only
// compare-and-swap refuses the unsubscribe before any release, the release leaves a claim whose
// recorded order is above the unsubscribe's, and the return that keeps every named lane reads the
// leader's row and refuses; this test does not tell them apart. Control: no newer registration; the
// unsubscribe at order 6 answers 200 and hands the claim back.
func TestALaneUnsubscribeOvertakenByANewerRegistrationLeavesTheClaim(t *testing.T) {
	t.Parallel()
	const a = "notifications.team.overtaken-lane-a"
	for _, tc := range []struct {
		name  string
		role  string
		newer bool
	}{
		{name: "a registration at order 7 lands right after the unsubscribe's order check", role: "order-overtaken-lane-role", newer: true},
		{name: "control: no newer registration", role: "order-unovertaken-lane-role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lane := contracts.RoleTopicPrefix + tc.role
			rig := newInterestRig(t)
			requireApplied(t, rig.register(t, 5, a), "the registration at order 5")
			requireApplied(t, postInterestRequest(t, rig.mux, "/v1/roles/set", map[string]any{"session_id": interestSession, "role": tc.role}), "the claim of "+tc.role)
			rig.requireTopics(t, "after the claim of "+tc.role, a, lane)
			var newer *httptest.ResponseRecorder
			if tc.newer {
				afterOwnLeaderRead(t, rig.deps.registry, interestSession, func() {
					newer = rig.register(t, 7, a)
				})
			}
			encoded, err := json.Marshal(map[string]any{"session_id": interestSession, "topics": []string{lane}, "interest_order": 6})
			if err != nil {
				t.Fatalf("encode the unsubscribe of %s: %v", lane, err)
			}
			unsubscribed := httptest.NewRecorder()
			rig.mux.ServeHTTP(unsubscribed, markedOwn(httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", bytes.NewReader(encoded))))
			answer := fmt.Sprintf("%d %s", unsubscribed.Code, strings.TrimSpace(unsubscribed.Body.String()))
			claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), tc.role)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the unsubscribe: %v", tc.role, err)
			}
			if !tc.newer {
				if unsubscribed.Code != http.StatusOK || (claim.HolderSessionID == interestSession && !claim.HandedBack) {
					t.Errorf("control: the unsubscribe of %s at order 6 answered %s and %s's claim reads %+v, want 200 and the claim handed back or released", lane, answer, tc.role, claim)
				}
				return
			}
			switch {
			case newer == nil:
				t.Fatalf("UNKNOWN: the unsubscribe at order 6 (answered %s) read no row from the leader, so no registration landed after its order check", answer)
			case newer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 7 answered %d %s, want 200", newer.Code, newer.Body.String())
			}
			var refusal struct {
				Reason      string `json:"reason"`
				StoredOrder uint64 `json:"stored_order"`
			}
			_ = json.Unmarshal(unsubscribed.Body.Bytes(), &refusal)
			if unsubscribed.Code != http.StatusConflict || refusal.Reason != orderSupersededReason || refusal.StoredOrder != 7 {
				t.Errorf("the unsubscribe of %s at order 6, overtaken by a registration at order 7 right after its order check, answered %s, want 409 %s naming stored_order 7",
					lane, answer, orderSupersededReason)
			}
			if claim.HolderSessionID != interestSession || claim.HandedBack {
				t.Errorf("the unsubscribe of %s at order 6, overtaken by a registration at order 7 right after its order check, answered %s, and %s's claim reads %+v, want it held by %s and not handed back: the overtaken unsubscribe handed back a claim the newer registration relies on",
					lane, answer, tc.role, claim, interestSession)
			}
		})
	}
}

// Witness for planted faults 09 and 15 (effect table v6, section 8
// item 1 and section 9 item 1: a release that fails after the win leaves the admission found joined
// with the token, and the consumer filter its widening left). Schedule: on an
// edge listener serving PRIV, SECOND and THIRD, a session registered at order 6 under a PRIV and
// SECOND token follows PRIV-1's comments and SECOND's issues and claims SECOND's role. A registration
// at order 7 under a PRIV and THIRD token names PRIV-1's comments alone, wins its row's
// compare-and-swap, writes its entry (PRIV and THIRD), and its release of the SECOND claim fails: the
// role bucket refuses the claim's delete (roleDeleteFault). After its retryable 503 the admission must
// be the found one joined with the token, PRIV, SECOND and THIRD, and the filter the union of the one
// it found and its plan, with SECOND's issues. Under main's edge rule (#14291: an edge gives a frame
// back while the session's admission differs from its entry) that admission differs from the entry,
// so a message on the session's THIRD agent subject (a project only the new token lists), an event on
// SECOND's issues and a marker, all stored after the 503, must each be given back to the server, at
// two deliveries or more, and none withheld and acknowledged or relayed. Then the client retries the
// same registration at once, or, with no retry, the session's next registration (order 8) runs; after
// its 200 the THIRD message and the marker must each reach the session once. SECOND's event is that
// registration's to decide: it releases the claim and narrows the filter to its row. Fault 09 leaves
// the admission as found, without THIRD; fault 15 narrows the filter to the leader's row, without
// SECOND's issues, so SECOND's event is never delivered to be given back. Control: the release
// succeeds, and the win admits the token's projects, PRIV and THIRD, and narrows the filter to the
// row: the THIRD message reaches the session and the SECOND event does not.
func TestANumberedRegistrationWhoseReleaseFailsAfterItsWinKeepsItsTokensProjectsAndItsWidenedFilter(t *testing.T) {
	t.Parallel()
	const (
		role         = "legion-second-second-1-reviewer"
		own          = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		secondIssues = "notifications.dispatch.issue.SECOND.>"
		secondEvent  = "notifications.dispatch.issue.SECOND.SECOND-1.comment.created"
	)
	for _, tc := range []struct {
		name    string
		session string
		fails   bool
		then    uint64
	}{
		{name: "the release of the SECOND claim fails after the registration's win, and the client retries at once", session: "ses_release_fails_union", fails: true, then: 7},
		{name: "the release of the SECOND claim fails after the registration's win, and the next registration follows with no retry", session: "ses_release_fails_union_next", fails: true, then: 8},
		{name: "control: the release of the SECOND claim succeeds", session: "ses_release_succeeds_union"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newOrderEdgeSession(t, tc.session)
			wide := s.token("wide", "PRIV", "SECOND")
			requireStatus(t, s.register(t, wide, 6, own, secondIssues), http.StatusOK, "the registration at order 6 under a PRIV and SECOND token")
			requireStatus(t, s.rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, role)), http.StatusOK, "the session's claim of "+role)
			warmSession(t, s.rig, s.standIn, tc.session)
			answers := watchRelayAnswers(t, s.rig, tc.session)
			armed, hits := failRoleDeletes(t, s.rig.deps.registry, role)
			armed.Store(tc.fails)
			narrow := s.token("narrow", "PRIV", "THIRD")
			answer := s.register(t, narrow, 7, own)
			armed.Store(false)
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if row, _, err := s.rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 7 {
				t.Fatalf("UNKNOWN: after the registration at order 7 (answered %s) the leader's row is at order %d (%v), want 7: it did not win", outcome, row.InterestOrder, err)
			}
			claim, err := s.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration: %v", role, err)
			}
			switch {
			case tc.fails && (hits.Load() == 0 || claim.HolderSessionID != tc.session):
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %s) made %d refused deletes of %s's claim, which reads %+v: its release did not fail on that claim", outcome, hits.Load(), role, claim)
			case tc.fails && answer.Code != http.StatusServiceUnavailable:
				t.Fatalf("UNKNOWN: the registration at order 7 whose release failed after its win answered %s, want a 503", outcome)
			case !tc.fails && (answer.Code != http.StatusOK || claim.HolderSessionID == tc.session):
				t.Fatalf("UNKNOWN: the registration at order 7 answered %s and %s's claim reads %+v, want 200 and the claim released", outcome, role, claim)
			}
			admitted, _ := s.rig.deps.consumers.admissions.of(tc.session)
			if tc.fails && !sameProjects(admitted, []string{"PRIV", "SECOND", "THIRD"}) {
				t.Errorf("after the registration at order 7 under a PRIV and THIRD token, whose release of %s failed after its win, answered %s, the edge admits %v, want the found admission joined with the token, [PRIV SECOND THIRD]: the admission does not hold THIRD, a project of the registration's token",
					role, outcome, admitted)
			}
			third, thirdSeq := s.rig.storeEvent(t, contracts.AgentSubject("THIRD", tc.session))
			second, secondSeq := s.rig.storeEvent(t, secondEvent)
			marker, markerSeq := s.rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			filters := func() string {
				if info, err := s.rig.consumers.Info(testwait.Context(t), tc.session); err == nil {
					return fmt.Sprint(info.Config.FilterSubjects)
				}
				return "unread"
			}
			if !tc.fails {
				frames := receiveThrough(t, s.standIn, marker.EventID)
				if !framesCarry(frames, third.EventID) {
					t.Errorf("after the registration at order 7 under a PRIV and THIRD token answered %s, a message on the session's THIRD agent subject did not reach it before the marker stored after it (frames %v; the edge admits %v): the admission does not hold THIRD, a project of the registration's token",
						outcome, frameEvents(frames), admitted)
				}
				if framesCarry(frames, second.EventID) {
					t.Errorf("control: after the registration at order 7 that released %s answered %s, SECOND's event %s reached the session (frames %v; the edge admits %v; the consumer filters on %s)",
						role, outcome, second.EventID, frameEvents(frames), admitted, filters())
				}
				return
			}
			thirdFrame := watchedFrame{what: "the message " + third.EventID + " on the session's THIRD agent subject", eventID: third.EventID, seq: thirdSeq}
			secondFrame := watchedFrame{what: "SECOND's event " + second.EventID, eventID: second.EventID, seq: secondSeq}
			markerFrame := watchedFrame{what: "the marker " + marker.EventID + " on the session's agent subject", eventID: marker.EventID, seq: markerSeq}
			if reached, notGivenBack := awaitFramesGivenBack(t, answers, s.standIn, thirdFrame, secondFrame, markerFrame); len(reached) > 0 || len(notGivenBack) > 0 {
				t.Errorf("after the registration at order 7, whose release of %s failed after its win, answered %s, the edge must give back each frame stored after the 503 while its admission (%v), the found one joined with the token, differs from the entry, and withhold none: %s; the session received %v (the consumer filters on %s): the filter or the admission was narrowed though the release failed",
					role, outcome, admitted, strings.Join(notGivenBack, "; "), frameEvents(reached), filters())
				return
			}
			then := s.register(t, narrow, tc.then, own)
			if then.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: %s answered %d %s, want 200", thenRegistration(7, tc.then), then.Code, strings.TrimSpace(then.Body.String()))
			}
			if frames, notOnce := awaitFramesDeliveredOnce(t, answers, s.standIn, thirdFrame, markerFrame); len(notOnce) > 0 {
				now, _ := s.rig.deps.consumers.admissions.of(tc.session)
				t.Errorf("after the registration at order 7, whose release of %s failed after its win, answered %s, and %s answered 200, each frame given back must reach the session once: %s (frames %v; the edge admits %v): the admission does not hold THIRD, a project of the registration's token",
					role, outcome, thenRegistration(7, tc.then), strings.Join(notOnce, "; "), frameEvents(frames), now)
			}
		})
	}
}

// registrationLockUsers is how many registrations of sessionID hold or wait on the
// listener's registration lock for it (sessionDelivery.registrationLocks).
func registrationLockUsers(d *sessionDelivery, sessionID string) int {
	d.registrationLocks.mu.Lock()
	defer d.registrationLocks.mu.Unlock()
	if held := d.registrationLocks.locks[sessionID]; held != nil {
		return held.users
	}
	return 0
}

// Witness for planted fault 16 (D-read: the decision read's order
// check, subscribeHandler's decide). Schedule: on one listener, a session registered at order 10 is
// kept for the unchanged path (a full registration, then a heartbeat that takes the unchanged path).
// A registration at order 11 (R11) reads the row from the stream's leader for its decision, under
// the session's registration lock; right after that read (afterOwnLeaderRead) a late heartbeat at
// order 10 (S) starts and waits on that lock. R11 then takes the full path, wins, and keeps its
// registration for the unchanged path. S's decision read finds order 11 and refuses it 409 before
// any effect: the registration S started with is not R11's, so its refusal forgets none
// (forgetGeneration), and R11's next heartbeat takes the unchanged path. Fault 16 lets S past its
// decision read: it begins a registration of its own (registrationMemory.begin), which drops R11's,
// before its plan refuses it with the same 409, so R11's next heartbeat takes the full path again,
// with a consumer call and its row, entry and known-record writes that only a refused call caused.
// Control: S starts after R11's answer; its refusal forgets the registration it started with,
// R11's, as main forgets it for any refused registration, and the next heartbeat takes the full path.
func TestALateHeartbeatRefusedAtItsDecisionReadLeavesTheNewerRegistrationsUnchangedPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		waits bool
		want  causeWant
	}{
		{name: "the late heartbeat waits on the registration lock the newer registration holds", waits: true, want: wantUnchangedPath},
		{name: "control: the late heartbeat starts after the newer registration's answer", want: wantFullPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCauseCase(t, causeRigConfig{})
			s := newCauseSession(t, "late_heartbeat", "notifications.team.late-heartbeat")
			late, newer := s.body.with("interest_order", 10), s.body.with("interest_order", 11)
			s.body = late
			c.keep(t, s)
			send := func(ctx context.Context, body causeBody) <-chan *httptest.ResponseRecorder {
				encoded := s.encoded(t, body)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					answered <- c.a.sendWithContext(ctx, http.MethodPost, "/v1/interests/subscribe", encoded, s.caller)
				}()
				return answered
			}
			var newerAnswer, lateAnswer *httptest.ResponseRecorder
			if tc.waits {
				reached, resume := make(chan struct{}), make(chan struct{})
				resumeNewer := sync.OnceFunc(func() { close(resume) })
				t.Cleanup(resumeNewer)
				afterOwnLeaderRead(t, c.a.deps.registry, s.id, func() {
					close(reached)
					<-resume
				})
				newerAnswered := send(context.WithValue(context.Background(), ownRequestKey{}, true), newer)
				select {
				case <-reached:
				case answer := <-newerAnswered:
					t.Fatalf("UNKNOWN: the registration at order 11 answered %d %s before it read the row from the stream's leader", answer.Code, answer.Body.String())
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("UNKNOWN: the registration at order 11 read no row from the stream's leader within %s", listenerWaitBound(t))
				}
				lateAnswered := send(context.Background(), late)
				testwait.Eventually(t, "the late heartbeat at order 10 to wait on the registration lock the registration at order 11 holds (UNKNOWN where it never does)", func() bool {
					return registrationLockUsers(c.a.deps.consumers, s.id) == 2
				})
				resumeNewer()
				newerAnswer = testwait.Receive(t, "the answer of the registration at order 11", newerAnswered)
				lateAnswer = testwait.Receive(t, "the answer of the late heartbeat at order 10", lateAnswered)
			} else {
				newerAnswer = testwait.Receive(t, "the answer of the registration at order 11", send(context.Background(), newer))
				lateAnswer = testwait.Receive(t, "the answer of the late heartbeat at order 10", send(context.Background(), late))
			}
			requireStatus(t, newerAnswer, http.StatusOK, "the registration at order 11")
			requireOrderSuperseded(t, lateAnswer, "the late heartbeat at order 10", 11)
			s.body = newer
			c.register(t, s, "the heartbeat at order 11 after the late heartbeat's refusal", tc.want)
		})
	}
}
