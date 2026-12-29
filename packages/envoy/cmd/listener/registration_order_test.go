package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
	stored, err := c.a.harness.registry.Get(testwait.Context(t), s.id)
	if err != nil {
		t.Fatalf("read the stored interest of %s: %v", s.id, err)
	}
	if want := []string{contracts.LegacyAgentSubject(s.id), kept}; !slices.Equal(slices.Sorted(slices.Values(stored.Topics)), want) {
		t.Fatalf("after the refused registration through the second listener the row holds %v; want %v", stored.Topics, want)
	}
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

func (c *causeCase) unsubscribeOrdered(t *testing.T, s *causeSession, order uint64, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": s.id, "topics": topics, "interest_order": order})
	if err != nil {
		t.Fatalf("encode the unsubscribe of %s: %v", s.id, err)
	}
	return c.a.send(http.MethodPost, "/v1/interests/unsubscribe", string(body), nil)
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
	requireOrderSuperseded(t, c.unsubscribeOrdered(t, s, 5, again), "the unsubscribe of "+again+" at order 5, sent before the subscribe at order 6", 6)
	c.requireRowTopics(t, s, "after the unsubscribe at order 5", contracts.LegacyAgentSubject(s.id), kept, again)
}

func TestTheFirstHeartbeatAfterAnUnsubscribeAtANewOrderWritesOnce(t *testing.T) {
	t.Parallel()
	const a, removed = "notifications.team.after-unsubscribe-a", "notifications.team.after-unsubscribe-removed"
	c := newCauseCase(t, causeRigConfig{})
	s := newCauseSession(t, "order_after_unsubscribe", a, removed)
	s.body = s.body.with("interest_order", 10)
	c.keep(t, s)
	requireApplied(t, c.unsubscribeOrdered(t, s, 11, removed), "the unsubscribe of "+removed+" at order 11")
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
	requireApplied(t, c.unsubscribeOrdered(t, s, 11, removed), "the unsubscribe of "+removed+" at order 11")
	c.register(t, s, "the heartbeat that reuses order 10 and still names "+removed,
		causeWant{path: causeFull, status: http.StatusConflict, reason: orderSupersededReason})
	c.requireRowTopics(t, s, "after the reused heartbeat", contracts.LegacyAgentSubject(s.id), a)
	s.body = s.body.with("interest_order", 12).with("topics", []string{a})
	c.register(t, s, "the next heartbeat, at order 12", wantFullPath)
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
	entries := &bucketWriteProbe{}
	began := time.Now()
	c := newHeartbeatCase(t, causeRigConfig{
		storeOptions:   []store.OpenOption{store.WithClock(func() time.Time { return began })},
		sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entries.wrap)},
	})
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
		var failed atomic.Bool
		entries.beforeSend = func(kind, entryKey string) error {
			if kind == "Update" && entryKey == s.id && failed.CompareAndSwap(false, true) {
				return errEntryWritePlanted
			}
			return nil
		}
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
