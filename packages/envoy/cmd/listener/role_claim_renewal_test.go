package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/alonetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shapetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

type roleClaimRenewalRig struct {
	t         *testing.T
	deps      *listenerDeps
	registry  *store.Registry
	roleKV    natsgo.KeyValue
	logs      *logtest.Buffer
	subscribe http.Handler
	clock     *listenerClock
}

func newRoleClaimRenewalRig(t *testing.T) *roleClaimRenewalRig {
	t.Helper()
	registry, sessions := setupSessionsTest(t, nil, nil)
	return roleClaimRenewalRigOver(t, setupPublishTestClient(t), registry, sessions)
}

func newRoleClaimRenewalRigOn(t *testing.T) *roleClaimRenewalRig {
	t.Helper()
	clock := &listenerClock{now: time.Now()}
	stores := setupPublishTestClient(t)
	registry, err := store.Open(t.Context(), stores.Conn, store.WithReplicas(1), store.WithClock(clock.Now), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the listener's registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), stores.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)),
		session.WithSessionClock(clock.Now))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the session registry's cache: %v", err)
	}
	rig := roleClaimRenewalRigOver(t, setupPublishTestClient(t), registry, sessions)
	rig.clock = clock
	return rig
}

func roleClaimRenewalRigOver(t *testing.T, client *bus.Client, registry *store.Registry, sessions *session.SessionRegistry) *roleClaimRenewalRig {
	t.Helper()
	logs := &logtest.Buffer{}
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}))
	holdDeliveryBounds(deps.delivery)
	return &roleClaimRenewalRig{
		t:         t,
		deps:      deps,
		registry:  registry,
		roleKV:    registryRoleKV(t, registry),
		logs:      logs,
		subscribe: subscribeHandler(deps, "test-machine", logging.NewWithWriter("test", logs)),
	}
}

func (r *roleClaimRenewalRig) seed(role string, claim store.RoleClaim) store.RoleClaim {
	r.t.Helper()
	record, err := json.Marshal(claim)
	if err != nil {
		r.t.Fatalf("encode %s's claim: %v", role, err)
	}
	if _, err := r.roleKV.Put(role, record); err != nil {
		r.t.Fatalf("store %s's claim: %v", role, err)
	}
	if _, err := r.registry.UpsertWithin(testwait.Context(r.t), store.Interest{SessionID: claim.HolderSessionID, MachineID: "test-machine"}, []string{contracts.RoleTopicPrefix + role}, nil); err != nil {
		r.t.Fatalf("register %s's interest in %s's lane: %v", claim.HolderSessionID, role, err)
	}
	testwait.Until(r.t, fmt.Sprintf("%s's claim to reach the role claim view", role), func() (string, bool) {
		held, err := r.registry.RolesHeldBy(claim.HolderSessionID)
		return fmt.Sprintf("%s holds %v (%v)", claim.HolderSessionID, held, err), err == nil && slices.Contains(held, role)
	})
	return r.stored(role)
}

func (r *roleClaimRenewalRig) stored(role string) store.RoleClaim {
	r.t.Helper()
	return storedRoleClaim(r.t, r.registry, role)
}

func (r *roleClaimRenewalRig) register(sessionID, instance string) {
	r.t.Helper()
	registerThrough(r.t, r.subscribe, sessionID, instance)
}

func lapsedClaim(holder, instance string) store.RoleClaim {
	return lapsedClaimAt(holder, instance, time.Now())
}

func lapsedClaimAt(holder, instance string, now time.Time) store.RoleClaim {
	claimed := now.Add(-time.Hour).UnixMilli()
	return store.RoleClaim{
		HolderSessionID:   holder,
		ClaimedAt:         claimed,
		PreviousSessionID: "ses_renewal_predecessor",
		ClientInstanceID:  instance,
		RenewedAt:         claimed,
	}
}

func TestARegistrationRenewsTheClaimsItsOwnProcessHolds(t *testing.T) {
	t.Parallel()
	const (
		role      = "legion-controller"
		sessionID = "ses_renewing_holder"
	)
	rig := newRoleClaimRenewalRigOn(t)
	seeded := rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
	rig.clock.Advance(contracts.SessionHeartbeat)
	registered := rig.clock.Now().UnixMilli()

	rig.register(sessionID, holdingProcess)

	renewed := rig.stored(role)
	if renewed.RenewedAt != registered {
		t.Fatalf("the claim was renewed at %d, want the registration's own moment on the registry's clock, %d (it was claimed at %d)",
			renewed.RenewedAt, registered, seeded.ClaimedAt)
	}
	if renewed.HolderSessionID != seeded.HolderSessionID || renewed.ClaimedAt != seeded.ClaimedAt ||
		renewed.PreviousSessionID != seeded.PreviousSessionID || renewed.ClientInstanceID != seeded.ClientInstanceID {
		t.Fatalf("the renewed claim is %+v, want %+v with its renewal alone moved", renewed, seeded)
	}
}

func TestAnAdoptingRegistrationNamesItsProcessOnAClaimThatNamesNone(t *testing.T) {
	t.Parallel()
	const (
		role      = "legion-controller"
		sessionID = "ses_adopting_holder"
	)
	rig := newRoleClaimRenewalRigOn(t)
	seeded := rig.seed(role, lapsedClaimAt(sessionID, "", rig.clock.Now()))
	rig.clock.Advance(contracts.SessionHeartbeat)
	registered := rig.clock.Now().UnixMilli()

	rig.register(sessionID, holdingProcess)

	adopted := rig.stored(role)
	if adopted.ClientInstanceID != holdingProcess {
		t.Fatalf("the adopted claim names the process %q, want the registering process %q", adopted.ClientInstanceID, holdingProcess)
	}
	if adopted.RenewedAt != registered {
		t.Fatalf("the adopted claim was renewed at %d, want the registration's own moment on the registry's clock, %d", adopted.RenewedAt, registered)
	}
	if adopted.HolderSessionID != seeded.HolderSessionID || adopted.ClaimedAt != seeded.ClaimedAt || adopted.PreviousSessionID != seeded.PreviousSessionID {
		t.Fatalf("the adopted claim is %+v, want %+v with its process and renewal alone written", adopted, seeded)
	}
}

const largestShapeHolder = "ses_largest_holder"

// If this test fails because it is brittle, delete it.
func TestARegistrationOfTheLargestShapeInProductionStillRenewsItsClaim(t *testing.T) {
	t.Parallel()
	const role = "legion-controller"
	topics := shapetest.Topics(role)
	body, err := json.Marshal(map[string]any{
		"session_id":         largestShapeHolder,
		"topics":             topics,
		"delivery":           map[string]any{"consumer": true, "epoch": "e"},
		"client_instance_id": holdingProcess,
	})
	if err != nil {
		t.Fatalf("encode the registration: %v", err)
	}
	consumer, ok := bus.SessionConsumerName(largestShapeHolder)
	if !ok {
		t.Fatalf("%s can have no session consumer", largestShapeHolder)
	}
	rig := newRoleClaimRenewalRigOn(t)
	budgetsUntilTheDeadline(t, rig.deps)
	seeded := rig.seed(role, lapsedClaimAt(largestShapeHolder, "", rig.clock.Now()))
	creates := watchConsumerConfigs(t, rig.deps.client.Conn, consumer)
	rig.clock.Advance(contracts.SessionHeartbeat)
	registered := rig.clock.Now()

	started := time.Now()
	recorder := httptest.NewRecorder()
	rig.subscribe.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(body)))
	configs, filters := creates.read(t)
	t.Logf("registered %d topics in %s; the product gives a registration %s (sendRequestBudget), and this case gave it until the test binary's deadline; the server was handed %d configurations of consumer %s, %d filter subjects in all",
		len(topics), time.Since(started).Round(time.Millisecond), sendRequestBudget, configs, consumer, filters)

	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration of %d topics was answered %d %s, want 200", len(topics), recorder.Code, strings.TrimSpace(recorder.Body.String()))
	}
	if configs == 0 {
		t.Fatalf("UNKNOWN: the watch of the JetStream API saw no configuration of consumer %s, the one this registration creates, so the count read nothing", consumer)
	}
	if ceiling := largestShapeServerFilterCeiling(len(topics)); filters > ceiling {
		t.Fatalf("the registration of %d topics handed the server %d configurations of consumer %s, %d filter subjects in all, for it to check; want at most %d (largestShapeServerFilterCeiling)", len(topics), configs, consumer, filters, ceiling)
	}
	adopted := rig.stored(role)
	if adopted.ClientInstanceID != holdingProcess || adopted.RenewedAt != registered.UnixMilli() {
		var unrenewed []string
		for line := range strings.Lines(rig.logs.String()) {
			if strings.Contains(line, "left a role claim unrenewed") {
				unrenewed = append(unrenewed, strings.TrimSpace(line))
			}
		}
		t.Fatalf("the claim is now %+v, want %+v adopted by the registering process %q and renewed at the registration's moment on the registry's clock, %d; the route logged %q",
			adopted, seeded, holdingProcess, registered.UnixMilli(), unrenewed)
	}
	row, _, err := rig.registry.RefreshAt(testwait.Context(t), largestShapeHolder)
	if err != nil {
		t.Fatalf("read %s's record from the bucket: %v", largestShapeHolder, err)
	}
	stored := make(map[string]bool, len(row.Topics))
	for _, topic := range row.Topics {
		stored[topic] = true
	}
	for _, topic := range topics {
		if !stored[topic] {
			t.Fatalf("the bucket's record holds %d topics and lacks %s, one of the %d registered", len(row.Topics), topic, len(topics))
		}
	}
}

func largestShapeServerFilterCeiling(topics int) int { return topics * 3 / 2 }

type consumerConfigs struct {
	conn     *natsgo.Conn
	subs     []*natsgo.Subscription
	subjects []string
}

func watchConsumerConfigs(t *testing.T, conn *natsgo.Conn, consumer string) *consumerConfigs {
	t.Helper()
	w := &consumerConfigs{conn: conn, subjects: []string{
		"$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer,
		"$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + "." + consumer,
	}}
	for _, subject := range []string{"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>"} {
		sub, err := conn.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
		w.subs = append(w.subs, sub)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the consumer create subscriptions: %v", err)
	}
	return w
}

func (w *consumerConfigs) read(t *testing.T) (configs, filters int) {
	t.Helper()
	if err := w.conn.Flush(); err != nil {
		t.Fatalf("flush the consumer create subscriptions: %v", err)
	}
	ctx := testwait.Context(t)
	for _, sub := range w.subs {
		queued, _, err := sub.Pending()
		if err != nil {
			t.Fatalf("count the consumer create requests: %v", err)
		}
		for range queued {
			msg, err := sub.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read a queued consumer create request: %v", err)
			}
			if !slices.ContainsFunc(w.subjects, func(subject string) bool {
				return msg.Subject == subject || strings.HasPrefix(msg.Subject, subject+".")
			}) {
				continue
			}
			var request struct {
				Config *struct {
					FilterSubject  string   `json:"filter_subject"`
					FilterSubjects []string `json:"filter_subjects"`
				} `json:"config"`
			}
			if err := json.Unmarshal(msg.Data, &request); err != nil || request.Config == nil {
				t.Fatalf("a create request on %s did not decode to a configuration (%v): %q", msg.Subject, err, msg.Data)
			}
			configs++
			filters += len(request.Config.FilterSubjects)
			if request.Config.FilterSubject != "" {
				filters++
			}
		}
	}
	return configs, filters
}

const reduceAllocsChildEnv = "ENVOY_TEST_LARGEST_SHAPE_REDUCE_ALLOCS_CHILD"

const consumerFilterAllocsPerTopic = 36

const reduceAllocsPerTopic = 3

//nolint:paralleltest // its run alone counts allocations with testing.AllocsPerRun, which panics during a parallel test.
func TestReducingTheLargestShapeInProductionAllocatesPerSubjectNotPerPair(t *testing.T) {
	if !alonetest.Child(reduceAllocsChildEnv) {
		alonetest.Run(t, reduceAllocsChildEnv, 2)
		return
	}
	topics := shapetest.Planned("legion-controller", largestShapeHolder)
	var filter []string
	filterAllocs := testing.AllocsPerRun(1, func() { filter = sessionConsumerFilter(largestShapeHolder, topics) })
	forms := 0
	for _, subject := range filter {
		forms += len(contracts.TopicForms(subject))
	}
	alonetest.Measured(t, "%v allocations for the consumer filter of %d planned topics, %d subjects; %.2f a topic",
		filterAllocs, len(topics), len(filter), filterAllocs/float64(len(topics)))
	var filters []string
	own := bus.SessionOwnSubjects(largestShapeHolder)
	reduceAllocs := testing.AllocsPerRun(1, func() { filters = bus.SessionConsumerFilters(own, filter) })
	alonetest.Measured(t, "%v allocations to reduce those %d subjects in %d forms to %d filters; %.2f a topic",
		reduceAllocs, len(filter), forms, len(filters), reduceAllocs/float64(len(topics)))
	if bound := float64(consumerFilterAllocsPerTopic * len(topics)); filterAllocs > bound {
		t.Errorf("the consumer filter of %d planned topics made %v allocations, more than %v (%d a topic): it does more than the filter rules, forms, provenance and one reduction of each topic", len(topics), filterAllocs, bound, consumerFilterAllocsPerTopic)
	}
	if bound := float64(reduceAllocsPerTopic * len(topics)); reduceAllocs > bound {
		t.Errorf("reducing the consumer filter of %d planned topics made %v allocations, more than %v (%d a topic): it allocates for more than the forms of each subject and one split of each, as INFRA-1555's split of every pair it weighed did", len(topics), reduceAllocs, bound, reduceAllocsPerTopic)
	}
}

func TestARegistrationFromAnotherProcessRenewsNothing(t *testing.T) {
	t.Parallel()
	const (
		role      = "legion-controller"
		sessionID = "ses_shared_id"
	)
	rig := newRoleClaimRenewalRigOn(t)
	seeded := rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
	rig.clock.Advance(contracts.SessionHeartbeat)

	rig.register(sessionID, secondProcess)

	if stored := rig.stored(role); !reflect.DeepEqual(stored, seeded) {
		t.Fatalf("the claim is now %+v, want it exactly as the holding process left it, %+v", stored, seeded)
	}
}

func TestARegistrationWhoseRoleClaimViewCannotAnswerRenewsTheClaimItsRowNames(t *testing.T) {
	t.Parallel()
	const (
		role      = "legion-controller"
		sessionID = "ses_refilling_view"
	)
	rig := newRoleClaimRenewalRigOn(t)
	seeded := rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
	refuseRoleClaimView(t, rig.registry)
	if _, err := rig.registry.RolesHeldBy(sessionID); !errors.Is(err, store.ErrRoleViewNotReady) {
		t.Fatalf("RolesHeldBy(%s) answered %v, want ErrRoleViewNotReady: the case is a view that cannot answer", sessionID, err)
	}
	rig.clock.Advance(contracts.SessionHeartbeat)
	registered := rig.clock.Now().UnixMilli()

	rig.register(sessionID, holdingProcess)

	stored := rig.stored(role)
	if stored.RenewedAt != registered || stored.HolderSessionID != sessionID || stored.ClientInstanceID != holdingProcess {
		t.Fatalf("the claim is now %+v, want %+v renewed by the registration at its moment on the registry's clock, %d: its row names the role", stored, seeded, registered)
	}
	if strings.Contains(rig.logs.String(), "left a role claim unrenewed") {
		t.Fatalf("the route logged a renewal failure for a view that cannot answer:\n%s", rig.logs.String())
	}
}

type racingRoleClaimUpdate struct {
	natsgo.KeyValue

	updates           int
	beforeFirstUpdate func(natsgo.KeyValue)
}

func (kv *racingRoleClaimUpdate) Update(key string, value []byte, revision uint64) (uint64, error) {
	kv.updates++
	if kv.updates == 1 {
		kv.beforeFirstUpdate(kv.KeyValue)
	}
	return kv.KeyValue.Update(key, value, revision)
}

func TestARegistrationWhoseRenewalLosesItsCompareAndSwapStillRegisters(t *testing.T) {
	t.Parallel()
	const (
		role      = "legion-controller"
		sessionID = "ses_raced_holder"
	)
	rig := newRoleClaimRenewalRigOn(t)
	rig.seed(role, lapsedClaimAt(sessionID, holdingProcess, rig.clock.Now()))
	winner := lapsedClaimAt(sessionID, secondProcess, rig.clock.Now())
	winner.ClaimedAt, winner.RenewedAt = rig.clock.Now().UnixMilli(), rig.clock.Now().UnixMilli()
	record, err := json.Marshal(winner)
	if err != nil {
		t.Fatalf("encode the claim that wins the race: %v", err)
	}
	racing := &racingRoleClaimUpdate{KeyValue: rig.roleKV}
	racing.beforeFirstUpdate = func(kv natsgo.KeyValue) {
		if _, err := kv.Put(role, record); err != nil {
			t.Errorf("land the claim that wins the race: %v", err)
		}
	}
	setRegistryRoleKV(t, rig.registry, racing)
	rig.clock.Advance(contracts.SessionHeartbeat)

	rig.register(sessionID, holdingProcess)

	if racing.updates != 1 {
		t.Fatalf("the renewal made %d conditional updates, want exactly one: a lost renewal is never retried", racing.updates)
	}
	stored := rig.stored(role)
	stored.Revision, stored.Created = 0, time.Time{}
	if !reflect.DeepEqual(stored, winner) {
		t.Fatalf("the claim is now %+v, want the claim that won the race, %+v", stored, winner)
	}
}
