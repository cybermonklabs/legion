// The holder epoch at each Envoy route on INFRA-7055's list of role effects (inventory I-E of
// INFRA-7348's plan): an effect a holder's request makes on a role it names in holder_epochs is
// refused superseded where the claim its conditional write would be made over carries a later
// epoch, and writes nothing for that role, while the request's other effects go on.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// epochRouteHolder is the session whose process (holdingProcess) holds each row's roles, and
	// epochRouteOther the session another listener grants a role to between an effect's read and
	// its write.
	epochRouteHolder = "ses_epoch_route_holder"
	epochRouteOther  = "ses_epoch_route_other"
	// epochRouteRole is the role each row's effect acts on. It is the lost lane rows' controller
	// role, so the row that holds the copy a direct get reaches one write behind reads that copy
	// with requireCopyBehind.
	epochRouteRole = lostLaneRole
	// epochRouteSecondRole is the second role of the row whose one request acts on two roles.
	epochRouteSecondRole = "legion-controller"
	// epochRouteJoined is the topic the registration of that row adds beside the topics it renews.
	epochRouteJoined = "notifications.team.epoch-joined"
	// supersededReason is the reason a role_refusals entry names, spelled here and not read from
	// the listener, so the rows also run against a listener that predates it and fail there.
	supersededReason = "superseded"
)

// epochLane is role's lane topic, which a grant writes into its holder's interest record.
func epochLane(role string) string { return contracts.RoleTopicPrefix + role }

// epochRouteRig is one listener's interest routes over the package's shared server, every store
// they read open as main opens them, and another listener's store on the same buckets (other),
// which a row grants through between an effect's read and its write. The holder's session is
// registered live under holdingProcess, so no registration makes it live again and starts a
// handover that reads its claims.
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

// seed gives role to the holder's process, as that process's own claim does, with
// releaseKeptTopic, a topic of the holder's own, on its interest record beside the lane topic the
// grant writes there, and answers the claim the role bucket stream's leader then holds.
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

// seedPreviousBuild gives role to the holder's process as the previous build grants it, a claim
// that carries no epoch, with the holder's interest record carrying releaseKeptTopic and the lane
// topic as that grant leaves it, and answers the claim the leader then holds.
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

// requireLane fails the row unless the holder's interest record, as the bucket holds it, carries
// role's lane topic exactly when want says.
func (r *epochRouteRig) requireLane(t *testing.T, role string, want bool) {
	t.Helper()
	r.requireTopic(t, epochLane(role), want)
}

// requireTopic fails the row unless the holder's interest record carries topic exactly when want
// says.
func (r *epochRouteRig) requireTopic(t *testing.T, topic string, want bool) {
	t.Helper()
	if topics := epochRecordTopics(t, r.registry, epochRouteHolder); slices.Contains(topics, topic) != want {
		t.Fatalf("%s's interest record holds %v, want %s there %t", epochRouteHolder, topics, topic, want)
	}
}

// claimReadInterleave is the role bucket with a hook run after each read of role's claim it
// answers, a direct get (Get) or a read from the bucket stream's leader (NewestFromLeader,
// bus.LeaderReads), each answered as the handle it stands in for answers it: by the bucket, and
// by leader. Every other call is the bucket's own.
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

// interleave lands change once, just after the next read of role's claim the rig's listener
// makes, so it falls between an effect's read of the claim and its conditional write over that
// read (claimReadInterleave). It answers the func that answers the claim the leader held once
// change landed, which fails the row where no read of the claim ran change or change failed.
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

// markerCopyKV is a copy of the role bucket one write behind a claim that landed over role's
// delete marker: a direct get of role answers the key as nats.go's Get answers a marker, not
// found, while the bucket stream's leader holds the claim. Every other call is the bucket's own.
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

// epochRouteAnswer is one effect's answer: the status, the body, the role refusals it names and
// whether it carries the key at all, and, for an unsubscribe, the topics it reports removed.
type epochRouteAnswer struct {
	status   int
	raw      string
	refusals []listenerwire.RoleEffectRefusal
	refused  bool
	removed  []string
}

// post sends body to path, the registration route or the unsubscribe route, and decodes the
// answer as that route's answer type.
func (r *epochRouteRig) post(t *testing.T, path string, body any) epochRouteAnswer {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s's body: %v", path, err)
	}
	recorder := httptest.NewRecorder()
	r.routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(encoded))))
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

// unsubscribe is POST /v1/interests/unsubscribe from the holder by the process instance names
// (none where it is empty), naming topics (none for a deregistration), stating epochs.
func (r *epochRouteRig) unsubscribe(t *testing.T, instance string, epochs map[string]uint64, topics []string) epochRouteAnswer {
	t.Helper()
	return r.post(t, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
		SessionID:        epochRouteHolder,
		Topics:           topics,
		ClientInstanceID: instance,
		HolderEpochs:     epochs,
	})
}

// requireNoRefusal fails the row unless the effect was answered 200 with no role_refusals key.
func requireNoRefusal(t *testing.T, what string, answer epochRouteAnswer) {
	t.Helper()
	if answer.status != http.StatusOK || answer.refused {
		t.Fatalf("%s answered %d %s, want 200 with no role_refusals: no role it named was refused", what, answer.status, answer.raw)
	}
}

// requireSuperseded fails the row unless the effect was answered 200 refusing role, and only
// role, as superseded.
func requireSuperseded(t *testing.T, what string, answer epochRouteAnswer, role string) {
	t.Helper()
	want := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}
	if answer.status != http.StatusOK || !slices.Equal(answer.refusals, want) {
		t.Fatalf("%s answered %d %s, want 200 with role_refusals %+v", what, answer.status, answer.raw, want)
	}
}

// requireNotRemoved fails the row unless the answer does not report topic removed.
func requireNotRemoved(t *testing.T, what string, answer epochRouteAnswer, topic string) {
	t.Helper()
	if slices.Contains(answer.removed, topic) {
		t.Fatalf("%s reports %s removed (%v), want it kept: the role it is the lane of was refused or stands", what, topic, answer.removed)
	}
}

// epochRouteEffect is one Envoy route on the list, as the holder's request makes its effect.
type epochRouteEffect struct {
	// id is the row id of the route in inventory I-E.
	id string
	// send makes the effect on roles, stating epochs; ordinary adds the request's ordinary
	// topic, which the request's other effects then act on.
	send func(t *testing.T, rig *epochRouteRig, epochs map[string]uint64, ordinary bool, roles ...string) epochRouteAnswer
	// committed fails the row unless the effect landed on role over the claim before.
	committed func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, before store.RoleClaim)
	// ordinaryWent fails the row unless the effect's ordinary topic was acted on as today.
	ordinaryWent func(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer)
	// deletesRecord is a deregistration, which deletes the holder's interest record but for the
	// lane topics of the roles it refused.
	deletesRecord bool
}

// lanes is the lane topics of roles, and releaseKeptTopic after them where ordinary is set.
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

// requireFreed fails the row unless the effect freed role: the leader holds no claim of it, the
// holder's record no longer carries its lane topic, and an unsubscribe names that topic removed.
func requireFreed(t *testing.T, rig *epochRouteRig, answer epochRouteAnswer, role string, named bool) {
	t.Helper()
	if after := epochLeaderClaim(t, rig.registry, role); after != (store.RoleClaim{}) {
		t.Fatalf("after the effect the leader holds %+v for %s, want no claim: the effect frees it", after, role)
	}
	rig.requireLane(t, role, false)
	if named && !slices.Contains(answer.removed, epochLane(role)) {
		t.Fatalf("the release reports %v removed, want %s among them", answer.removed, epochLane(role))
	}
}

// epochRouteEffects is inventory I-E: the renewal of POST /v1/interests/subscribe, the release of
// POST /v1/interests/unsubscribe naming a process, its hand-back mark stating none, and its
// deregistration with no topics, which releases each claim of the process.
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

// requireRefused fails the row unless effect's answer refused role superseded and wrote nothing
// for it: the leader holds standing, the claim the effect's write would have been made over, at
// its revision, so no claim, no marker and no mark was written, and the role's lane topic is not
// reported removed. Where laneStays, the holder's record still carries that lane topic; a row in
// which another session took the role leaves it off, since that grant took it.
func requireRefused(t *testing.T, effect epochRouteEffect, rig *epochRouteRig, answer epochRouteAnswer, role string, standing store.RoleClaim, laneStays bool) {
	t.Helper()
	requireSuperseded(t, effect.id, answer, role)
	if after := epochLeaderClaim(t, rig.registry, role); after != standing {
		t.Fatalf("after the refused effect the leader holds %+v for %s, want %+v at its revision: a refused effect writes no claim, no marker and no mark", after, role, standing)
	}
	requireNotRemoved(t, effect.id, answer, epochLane(role))
	if laneStays {
		rig.requireLane(t, role, true)
	}
}

// I-E, the Envoy routes on the list. For each, one subtest named by its row id, whose rows are: an
// effect stating the claim's epoch commits; one stating an older epoch is refused superseded in a
// 200 and writes nothing for the role, whose lane topic stays; in one request, a second role at
// its own epoch and an ordinary topic go on beside the refused role; an effect stating no epoch,
// one stating an epoch above the claim's and one stating an epoch for a claim that carries none
// get today's checks; and five rows that change the claim between the effect's read and its
// write (a to e), each landed by another listener's store through a hook in the effect's own read
// of the claim (claimReadInterleave).
func TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded(t *testing.T) {
	t.Parallel()
	for _, effect := range epochRouteEffects() {
		t.Run(effect.id, func(t *testing.T) {
			t.Parallel()
			runEpochRouteRows(t, effect)
		})
	}
}

func runEpochRouteRows(t *testing.T, effect epochRouteEffect) {
	role, second := epochRouteRole, epochRouteSecondRole

	t.Run("an effect stating the claim's epoch commits", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireNoRefusal(t, effect.id, answer)
		effect.committed(t, rig, answer, role, before)
	})

	t.Run("an effect stating an older epoch is refused superseded and writes nothing", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch() - 1}, false, role)

		requireRefused(t, effect, rig, answer, role, before, true)
	})

	t.Run("a second role at its epoch and an ordinary topic go on beside the refused role in one request", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		refused := rig.seed(t, role)
		goesOn := rig.seed(t, second)

		answer := effect.send(t, rig, map[string]uint64{role: refused.HolderEpoch() - 1, second: goesOn.HolderEpoch()}, true, role, second)

		requireRefused(t, effect, rig, answer, role, refused, true)
		effect.committed(t, rig, answer, second, goesOn)
		effect.ordinaryWent(t, rig, answer)
	})

	t.Run("an effect stating no epoch gets today's checks over a claim its holder lost and took back", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		first := rig.seed(t, role)
		mustGrantEpochRole(t, rig.other, epochRouteOther, secondProcess, role)
		before := mustGrantEpochRole(t, rig.other, epochRouteHolder, holdingProcess, role)
		if before.HolderEpoch() <= first.HolderEpoch() {
			t.Fatalf("UNKNOWN: the claim taken back carries epoch %d, not one above the first claim's %d, so the row tests nothing", before.HolderEpoch(), first.HolderEpoch())
		}

		answer := effect.send(t, rig, nil, false, role)

		requireNoRefusal(t, effect.id, answer)
		effect.committed(t, rig, answer, role, before)
	})

	t.Run("an effect stating an epoch above the claim's gets today's checks", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch() + 1}, false, role)

		requireNoRefusal(t, effect.id, answer)
		effect.committed(t, rig, answer, role, before)
	})

	t.Run("an effect stating an epoch for a claim that carries none gets today's checks", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seedPreviousBuild(t, role)

		answer := effect.send(t, rig, map[string]uint64{role: uint64(time.Now().UnixMicro())}, false, role)

		requireNoRefusal(t, effect.id, answer)
		effect.committed(t, rig, answer, role, before)
	})

	t.Run("a another session takes the role between the read and the write: superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		landed := rig.interleave(t, role, func(ctx context.Context) error {
			return grantEpochRole(ctx, rig.other, epochRouteOther, secondProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireRefused(t, effect, rig, answer, role, landed(), false)
	})

	t.Run("b the holder's own process claims again between the read and the write: not superseded, today's checks on the new grant", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		landed := rig.interleave(t, role, func(ctx context.Context) error {
			return grantEpochRole(ctx, rig.other, epochRouteHolder, holdingProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		regranted := landed()
		if regranted.HolderEpoch() != before.HolderEpoch() || regranted.GrantID == before.GrantID {
			t.Fatalf("UNKNOWN: the holder's own claim left %+v, not a new grant at the epoch %d it held, so the row tests nothing", regranted, before.HolderEpoch())
		}
		requireNoRefusal(t, effect.id, answer)
		// Today's checks stop at a grant that is not the one the effect read: a renewal's lost
		// write is dropped, and a release or a mark leaves the new grant standing.
		if after := epochLeaderClaim(t, rig.registry, role); after != regranted {
			t.Fatalf("after the effect the leader holds %+v for %s, want the new grant %+v it did not read, standing as it landed", after, role, regranted)
		}
		requireNotRemoved(t, effect.id, answer, epochLane(role))
		if !effect.deletesRecord {
			rig.requireLane(t, role, true)
		}
	})

	t.Run("c the holder loses the role and takes it back between the read and the write: superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		landed := rig.interleave(t, role, func(ctx context.Context) error {
			if err := grantEpochRole(ctx, rig.other, epochRouteOther, secondProcess, role); err != nil {
				return err
			}
			return grantEpochRole(ctx, rig.other, epochRouteHolder, holdingProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		takenBack := landed()
		if takenBack.HolderSessionID != epochRouteHolder || takenBack.HolderEpoch() <= before.HolderEpoch() {
			t.Fatalf("UNKNOWN: the claim taken back is %+v, not the holder's at an epoch above %d, so the row tests nothing", takenBack, before.HolderEpoch())
		}
		requireRefused(t, effect, rig, answer, role, takenBack, true)
	})

	t.Run("d as a with the copy a direct get reaches one write behind the leader: superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		restore := holdRoleCopyBehind(t, rig.registry, role)
		defer restore()
		landed := rig.interleave(t, role, func(ctx context.Context) error {
			return grantEpochRole(ctx, rig.other, epochRouteOther, secondProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireCopyBehind(t, rig.registry, epochRouteHolder, epochRouteOther)
		requireRefused(t, effect, rig, answer, role, landed(), false)
	})

	t.Run("e released and claimed again, then the effect from before the release while the direct copy holds the marker: superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := rig.registry.Remove(ctx, epochRouteHolder, []string{epochLane(role)}, store.RoleReleaseAuthority{ClientInstanceID: holdingProcess}); err != nil {
			t.Fatalf("release %s: %v", role, err)
		}
		if released := epochLeaderClaim(t, rig.registry, role); released != (store.RoleClaim{}) {
			t.Fatalf("UNKNOWN: the release left %+v for %s, not the delete marker, so the row tests nothing", released, role)
		}
		claimedAgain := mustGrantEpochRole(t, rig.registry, epochRouteHolder, holdingProcess, role)
		base := registryRoleKV(t, rig.registry)
		setRegistryRoleKV(t, rig.registry, markerCopyKV{KeyValue: base, role: role})
		defer setRegistryRoleKV(t, rig.registry, base)
		if direct, err := rig.registry.RoleClaim(ctx, role); err != nil || direct.Revision != 0 || claimedAgain.HolderEpoch() <= before.HolderEpoch() {
			t.Fatalf("UNKNOWN: a direct get of %s answers %+v (%v) and the claim made again carries epoch %d against %d before the release, not the marker below a later claim, so the row tests nothing",
				role, direct, err, claimedAgain.HolderEpoch(), before.HolderEpoch())
		}

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireRefused(t, effect, rig, answer, role, claimedAgain, true)
	})
}

// epochRouteNullBody is the body of effect id's request on role, as epochRouteEffects sends it
// with no ordinary topic, whose holder_epochs names role with JSON null: a client that holds no
// epoch for the role and writes the key anyway, as a JavaScript client writes an absent
// holder_epoch it read off an answer. A Go map of uint64 cannot carry null, so the body is built
// from the typed request and the key set by hand. It answers the route's path beside the body.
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

// An effect at an Envoy route on the list whose holder_epochs names its role with no epoch, as
// JSON null or as 0, carries no epoch, and gets today's checks of session and process: the spec's
// "An effect with no epoch ... gets today's checks" (dispatch://INFRA-7348/spec@v7, "The list of
// effects"). 0 is no epoch anywhere else this change reads one: no raise gives it, a claim whose
// RoleClaim.HolderEpoch is 0 carries none, and every answer leaves holder_epoch out for it. So the
// holder's own renewal, release, hand-back and deregistration over its own claim, which no change
// of holder followed, commit as they do with no holder_epochs at all; none is refused superseded.
// At 12c9124240ce each of the eight rows is refused superseded and writes nothing: the holder's
// renewal stops, so its claim lapses with no change of holder, and its release frees nothing.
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
