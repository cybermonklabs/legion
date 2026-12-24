package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	epochRouteHolder     = "ses_epoch_route_holder"
	epochRouteOther      = "ses_epoch_route_other"
	epochRouteRole       = lostLaneRole
	epochRouteSecondRole = "legion-controller"
	epochRouteJoined     = "notifications.team.epoch-joined"
	supersededReason     = "superseded"
)

func epochLane(role string) string { return contracts.RoleTopicPrefix + role }

type epochRouteRig struct {
	client   *bus.Client
	registry *store.Registry
	other    *store.Registry
	routes   *http.ServeMux
}

func newEpochRouteRig(t *testing.T) *epochRouteRig {
	t.Helper()
	registry, sessions := setupSessionsTest(t, nil, nil)
	client := setupPublishTestClient(t)
	deps := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client)})
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, "test-machine", epochRouteLogger(t))
	registerInstance(t, sessions, epochRouteHolder, holdingProcess)
	return &epochRouteRig{client: client, registry: registry, other: openEpochListenerStore(t, client), routes: routes}
}

func (r *epochRouteRig) seed(t *testing.T, role string) store.RoleClaim {
	t.Helper()
	if _, err := r.registry.Upsert(store.Interest{SessionID: epochRouteHolder, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
		t.Fatalf("register %s's interests: %v", epochRouteHolder, err)
	}
	claim := mustGrantEpochRole(t, r.registry, epochRouteHolder, holdingProcess, role)
	if claim.HolderSessionID != epochRouteHolder || claim.HolderEpoch() == 0 {
		t.Fatalf("UNKNOWN: the grant of %s left %+v, not a claim of %s carrying an epoch, so the row tests nothing", role, claim, epochRouteHolder)
	}
	r.requireLane(t, role, true)
	return claim
}

func (r *epochRouteRig) seedPreviousBuild(t *testing.T, role string) store.RoleClaim {
	t.Helper()
	if _, err := r.registry.Upsert(store.Interest{SessionID: epochRouteHolder, MachineID: "test-machine"}, []string{releaseKeptTopic, epochLane(role)}); err != nil {
		t.Fatalf("register %s's interests: %v", epochRouteHolder, err)
	}
	grantAsThePreviousBuild(t, r.client, role, epochRouteHolder, holdingProcess)
	claim := epochLeaderClaim(t, r.registry, role)
	if claim.HolderSessionID != epochRouteHolder || claim.HolderEpoch() != 0 {
		t.Fatalf("UNKNOWN: the previous build's grant of %s left %+v, not a claim of %s carrying no epoch, so the row tests nothing", role, claim, epochRouteHolder)
	}
	return claim
}

func (r *epochRouteRig) requireLane(t *testing.T, role string, want bool) {
	t.Helper()
	r.requireTopic(t, epochLane(role), want)
}

func (r *epochRouteRig) requireTopic(t *testing.T, topic string, want bool) {
	t.Helper()
	if topics := epochRecordTopics(t, r.registry, epochRouteHolder); slices.Contains(topics, topic) != want {
		t.Fatalf("%s's interest record holds %v, want %s there %t", epochRouteHolder, topics, topic, want)
	}
}

type claimReadInterleave struct {
	natsgo.KeyValue
	leader bus.KeyValue
	role   string
	after  func()
}

func (kv claimReadInterleave) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	kv.read(key)
	return entry, err
}

func (kv claimReadInterleave) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	kv.read(key)
	return entry, err
}

func (kv claimReadInterleave) read(key string) {
	if key == kv.role {
		kv.after()
	}
}

func (r *epochRouteRig) interleave(t *testing.T, role string, change func(ctx context.Context) error) func() store.RoleClaim {
	t.Helper()
	var armed atomic.Bool
	var landed atomic.Pointer[store.RoleClaim]
	armed.Store(true)
	after := func() {
		if !armed.CompareAndSwap(true, false) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := change(ctx); err != nil {
			t.Errorf("land the change of %s's claim between the effect's read and its write: %v", role, err)
			return
		}
		claim, err := r.other.RoleClaimFromLeader(ctx, role)
		if err != nil {
			t.Errorf("read %s's claim from the leader once the change landed: %v", role, err)
			return
		}
		landed.Store(&claim)
	}
	swapRegistryRoleHandle(t, r.registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(claimReadInterleave{KeyValue: old.Legacy(), leader: old, role: role, after: after}, old.WatchHandle(), old.Streams())
	})
	return func() store.RoleClaim {
		t.Helper()
		claim := landed.Load()
		if claim == nil {
			t.Fatalf("UNKNOWN: no read of %s's claim landed the change, so the row tests nothing", role)
		}
		return *claim
	}
}

type markerCopyKV struct {
	natsgo.KeyValue
	role string
}

func (kv markerCopyKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

type epochRouteAnswer struct {
	status   int
	raw      string
	refusals []listenerwire.RoleEffectRefusal
	refused  bool
	removed  []string
}

func (r *epochRouteRig) post(t *testing.T, path string, body any) epochRouteAnswer {
	t.Helper()
	return r.postOn(t, context.Background(), path, body)
}

func (r *epochRouteRig) postOn(t *testing.T, ctx context.Context, path string, body any) epochRouteAnswer {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s's body: %v", path, err)
	}
	recorder := httptest.NewRecorder()
	r.routes.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(string(encoded))))
	answer := epochRouteAnswer{status: recorder.Code, raw: strings.TrimSpace(recorder.Body.String())}
	t.Logf("POST %s %s answered %d: %s", path, encoded, answer.status, answer.raw)
	if answer.status != http.StatusOK {
		return answer
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode %s's answer %s: %v", path, answer.raw, err)
	}
	_, answer.refused = fields["role_refusals"]
	if path == "/v1/interests/subscribe" {
		var registered listenerwire.SubscribeResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &registered); err != nil {
			t.Fatalf("decode the registration's answer %s: %v", answer.raw, err)
		}
		answer.refusals = registered.RoleRefusals
		return answer
	}
	var unsubscribed listenerwire.UnsubscribeResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &unsubscribed); err != nil {
		t.Fatalf("decode the unsubscribe's answer %s: %v", answer.raw, err)
	}
	answer.refusals, answer.removed = unsubscribed.RoleRefusals, unsubscribed.Removed
	return answer
}

func (r *epochRouteRig) unsubscribe(t *testing.T, instance string, epochs map[string]uint64, topics []string) epochRouteAnswer {
	t.Helper()
	return r.post(t, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
		SessionID:        epochRouteHolder,
		Topics:           topics,
		ClientInstanceID: instance,
		HolderEpochs:     epochs,
	})
}

func requireNoRefusal(t *testing.T, what string, answer epochRouteAnswer) {
	t.Helper()
	if answer.status != http.StatusOK || answer.refused {
		t.Fatalf("%s answered %d %s, want 200 with no role_refusals: no role it named was refused", what, answer.status, answer.raw)
	}
}

func requireSuperseded(t *testing.T, what string, answer epochRouteAnswer, role string) {
	t.Helper()
	want := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}
	if answer.status != http.StatusOK || !slices.Equal(answer.refusals, want) {
		t.Fatalf("%s answered %d %s, want 200 with role_refusals %+v", what, answer.status, answer.raw, want)
	}
}

func requireNotRemoved(t *testing.T, what string, answer epochRouteAnswer, topic string) {
	t.Helper()
	if slices.Contains(answer.removed, topic) {
		t.Fatalf("%s reports %s removed (%v), want it kept: the role it is the lane of was refused or stands", what, topic, answer.removed)
	}
}

type epochRouteEffect struct {
	id            string
	send          func(t *testing.T, rig *epochRouteRig, epochs map[string]uint64, ordinary bool, roles ...string) epochRouteAnswer
	committed     func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, before store.RoleClaim)
	ordinaryWent  func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer)
	deletesRecord bool
}

func lanes(ordinary bool, roles ...string) []string {
	topics := make([]string, 0, len(roles)+1)
	for _, role := range roles {
		topics = append(topics, epochLane(role))
	}
	if ordinary {
		topics = append(topics, releaseKeptTopic)
	}
	return topics
}

func requireFreed(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, named bool) {
	t.Helper()
	if after := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(after, store.RoleClaim{}) {
		t.Fatalf("after the effect the leader holds %+v for %s, want no claim: the effect frees it", after, role)
	}
	rig.requireLane(t, role, false)
	if named && !slices.Contains(answer.removed, epochLane(role)) {
		t.Fatalf("the release reports %v removed, want %s among them", answer.removed, epochLane(role))
	}
}

func epochRouteEffects() []epochRouteEffect {
	return []epochRouteEffect{
		{
			id: "E1",
			send: func(t *testing.T, rig *epochRouteRig, epochs map[string]uint64, ordinary bool, _ ...string) epochRouteAnswer {
				t.Helper()
				topics := []string{releaseKeptTopic}
				if ordinary {
					topics = append(topics, epochRouteJoined)
				}
				return rig.post(t, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
					SessionID:        epochRouteHolder,
					Topics:           topics,
					ClientInstanceID: holdingProcess,
					Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"},
					HolderEpochs:     epochs,
				})
			},
			committed: func(t *testing.T, rig *epochRouteRig, _ epochRouteAnswer, role string, before store.RoleClaim) {
				t.Helper()
				after := epochLeaderClaim(t, rig.registry, role)
				if after.Revision <= before.Revision || after.HolderSessionID != before.HolderSessionID || after.GrantID != before.GrantID ||
					after.ClientInstanceID != holdingProcess || after.HandedBack {
					t.Fatalf("after the registration the leader holds %+v for %s, want %+v renewed by it: a later revision, the same holder, process and grant", after, role, before)
				}
				rig.requireLane(t, role, true)
			},
			ordinaryWent: func(t *testing.T, rig *epochRouteRig, _ epochRouteAnswer) {
				t.Helper()
				rig.requireTopic(t, epochRouteJoined, true)
			},
		},
		{
			id: "E2",
			send: func(t *testing.T, rig *epochRouteRig, epochs map[string]uint64, ordinary bool, roles ...string) epochRouteAnswer {
				t.Helper()
				return rig.unsubscribe(t, holdingProcess, epochs, lanes(ordinary, roles...))
			},
			committed: func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, _ store.RoleClaim) {
				t.Helper()
				requireFreed(t, rig, answer, role, true)
			},
			ordinaryWent: func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer) {
				t.Helper()
				rig.requireTopic(t, releaseKeptTopic, false)
				if !slices.Contains(answer.removed, releaseKeptTopic) {
					t.Fatalf("the release reports %v removed, want %s among them", answer.removed, releaseKeptTopic)
				}
			},
		},
		{
			id: "E3",
			send: func(t *testing.T, rig *epochRouteRig, epochs map[string]uint64, ordinary bool, roles ...string) epochRouteAnswer {
				t.Helper()
				return rig.unsubscribe(t, "", epochs, lanes(ordinary, roles...))
			},
			committed: func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, before store.RoleClaim) {
				t.Helper()
				after := epochLeaderClaim(t, rig.registry, role)
				if !after.HandedBack || after.Revision <= before.Revision || after.HolderSessionID != before.HolderSessionID || after.GrantID != before.GrantID {
					t.Fatalf("after the hand-back the leader holds %+v for %s, want %+v marked handed back: a later revision, the same holder and grant", after, role, before)
				}
				rig.requireLane(t, role, true)
				requireNotRemoved(t, "the hand-back", answer, epochLane(role))
			},
			ordinaryWent: func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer) {
				t.Helper()
				rig.requireTopic(t, releaseKeptTopic, false)
				if !slices.Contains(answer.removed, releaseKeptTopic) {
					t.Fatalf("the hand-back reports %v removed, want %s among them", answer.removed, releaseKeptTopic)
				}
			},
		},
		{
			id: "E4",
			send: func(t *testing.T, rig *epochRouteRig, epochs map[string]uint64, _ bool, _ ...string) epochRouteAnswer {
				t.Helper()
				return rig.unsubscribe(t, holdingProcess, epochs, nil)
			},
			committed: func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, _ store.RoleClaim) {
				t.Helper()
				requireFreed(t, rig, answer, role, false)
			},
			ordinaryWent: func(t *testing.T, rig *epochRouteRig, _ epochRouteAnswer) {
				t.Helper()
				rig.requireTopic(t, releaseKeptTopic, false)
			},
			deletesRecord: true,
		},
	}
}

func requireEffectRefused(t *testing.T, effect epochRouteEffect, rig *epochRouteRig, answer epochRouteAnswer, role string, standing store.RoleClaim, laneStays bool) {
	t.Helper()
	requireSuperseded(t, effect.id, answer, role)
	if after := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(after, standing) {
		t.Fatalf("after the refused effect the leader holds %+v for %s, want %+v at its revision: a refused effect writes no claim, no marker and no mark", after, role, standing)
	}
	requireNotRemoved(t, effect.id, answer, epochLane(role))
	if laneStays {
		rig.requireLane(t, role, true)
	}
}

const (
	epochRouteEdgeSession = "ses_epoch_route_edge"
	epochRouteEdgeProject = "PRIV"
	epochRouteEdgeTopic   = "notifications.dispatch.project.PRIV"
)

func edgeHeld(t *testing.T, session string, projects ...string) context.Context {
	t.Helper()
	caller := ciphertoken.Caller{Session: session, Person: "edge@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects}
	return withEdgeHold(withBrokerCaller(context.Background(), caller), epochRouteLogger(t))
}

func epochRouteNullBody(t *testing.T, id, role string) (string, map[string]any) {
	t.Helper()
	path, request := "/v1/interests/unsubscribe", any(nil)
	switch id {
	case "E1":
		path = "/v1/interests/subscribe"
		request = listenerwire.SubscribeRequest{
			SessionID:        epochRouteHolder,
			Topics:           []string{releaseKeptTopic},
			ClientInstanceID: holdingProcess,
			Delivery:         &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"},
		}
	case "E2":
		request = listenerwire.UnsubscribeRequest{SessionID: epochRouteHolder, Topics: lanes(false, role), ClientInstanceID: holdingProcess}
	case "E3":
		request = listenerwire.UnsubscribeRequest{SessionID: epochRouteHolder, Topics: lanes(false, role)}
	case "E4":
		request = listenerwire.UnsubscribeRequest{SessionID: epochRouteHolder, ClientInstanceID: holdingProcess}
	default:
		t.Fatalf("no request for route %s", id)
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("encode %s's request: %v", id, err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("decode %s's request %s: %v", id, encoded, err)
	}
	body["holder_epochs"] = map[string]any{role: nil}
	return path, body
}

func TestARoleEffectStatingANullOrZeroEpochGetsTodaysChecks(t *testing.T) {
	t.Parallel()
	role := epochRouteRole
	for _, effect := range epochRouteEffects() {
		t.Run(effect.id, func(t *testing.T) {
			t.Parallel()
			t.Run("stating 0", func(t *testing.T) {
				t.Parallel()
				rig := newEpochRouteRig(t)
				before := rig.seed(t, role)

				answer := effect.send(t, rig, map[string]uint64{role: 0}, false, role)

				requireNoRefusal(t, effect.id, answer)
				effect.committed(t, rig, answer, role, before)
			})
			t.Run("stating null", func(t *testing.T) {
				t.Parallel()
				rig := newEpochRouteRig(t)
				before := rig.seed(t, role)
				path, body := epochRouteNullBody(t, effect.id, role)

				answer := rig.post(t, path, body)

				requireNoRefusal(t, effect.id, answer)
				effect.committed(t, rig, answer, role, before)
			})
		})
	}
}
