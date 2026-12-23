// The holder epoch at each Envoy route on the list of role effects: an effect a holder's request
// makes on a role it names in holder_epochs is refused superseded where the claim its conditional
// write would be made over carries a later epoch, and writes nothing for that role, while the
// request's other effects go on.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	// supersededRenewalLine is the line the registration route writes of each renewal it was
	// refused as superseded, spelled here for the same reason.
	supersededRenewalLine = "registry refused a role claim renewal stating an older holder epoch than the claim's"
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

// interleaveClaimRead lands change once, just after the next read of role's claim registry makes,
// so it falls between an effect's read of the claim and its conditional write over that read
// (claimReadInterleave). other is another listener's store on the same buckets, which reads the
// claim the change left. It answers the func that answers the claim the leader held once change
// landed, which fails the row where no read of the claim ran change or change failed.
func interleaveClaimRead(t *testing.T, registry, other *store.Registry, role string, change func(ctx context.Context) error) func() store.RoleClaim {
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
		claim, err := other.RoleClaimFromLeader(ctx, role)
		if err != nil {
			t.Errorf("read %s's claim from the leader once the change landed: %v", role, err)
			return
		}
		landed.Store(&claim)
	}
	swapRegistryRoleHandle(t, registry, func(old bus.KeyValue) bus.KeyValue {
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
	return r.postOn(t, context.Background(), path, body)
}

// postOn is post with the request under ctx, which carries what admitted it (edgeHeld).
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
	// id is the row id of the route.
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
	if after := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(after, store.RoleClaim{}) {
		t.Fatalf("after the effect the leader holds %+v for %s, want no claim: the effect frees it", after, role)
	}
	rig.requireLane(t, role, false)
	if named && !slices.Contains(answer.removed, epochLane(role)) {
		t.Fatalf("the release reports %v removed, want %s among them", answer.removed, epochLane(role))
	}
}

// epochRouteEffects is the list: the renewal of POST /v1/interests/subscribe, the release of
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

// requireEffectRefused fails the row unless effect's answer refused role superseded and wrote nothing
// for it: the leader holds standing, the claim the effect's write would have been made over, at
// its revision, so no claim, no marker and no mark was written, and the role's lane topic is not
// reported removed. Where laneStays, the holder's record still carries that lane topic; a row in
// which another session took the role leaves it off, since that grant took it.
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
	t.Run("E1 unchanged path", func(t *testing.T) {
		t.Parallel()
		runUnchangedHeartbeatStatedEpochRows(t)
	})
	t.Run("edge: an unsubscribe stating an epoch for another project's role gets today's answer", func(t *testing.T) {
		t.Parallel()
		runEdgeUnsubscribeOfAnotherProjectsRole(t)
	})
	t.Run("edge: a stated epoch over a claim of the token's own project whose holder the edge hides gets the answer of no statement", func(t *testing.T) {
		t.Parallel()
		runEdgeStatedEpochOverAHiddenHolder(t)
	})
	t.Run("a broker token off the edge: a stated epoch over a claim the private rule hides from it gets the answer of no statement", func(t *testing.T) {
		t.Parallel()
		runPrivateStatedEpochOverAHiddenHolder(t)
	})
	t.Run("private list unreadable 503", func(t *testing.T) {
		t.Parallel()
		runPrivateStatedEpochWhileTheListIsUnreadable(t)
	})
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

		requireEffectRefused(t, effect, rig, answer, role, before, true)
	})

	t.Run("a second role at its epoch and an ordinary topic go on beside the refused role in one request", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		refused := rig.seed(t, role)
		goesOn := rig.seed(t, second)

		answer := effect.send(t, rig, map[string]uint64{role: refused.HolderEpoch() - 1, second: goesOn.HolderEpoch()}, true, role, second)

		requireEffectRefused(t, effect, rig, answer, role, refused, true)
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
		landed := interleaveClaimRead(t, rig.registry, rig.other, role, func(ctx context.Context) error {
			return grantEpochRole(ctx, rig.other, epochRouteOther, secondProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireEffectRefused(t, effect, rig, answer, role, landed(), false)
	})

	t.Run("b the holder's own process claims again between the read and the write: not superseded, today's checks on the new grant", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		landed := interleaveClaimRead(t, rig.registry, rig.other, role, func(ctx context.Context) error {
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
		if after := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(after, regranted) {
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
		landed := interleaveClaimRead(t, rig.registry, rig.other, role, func(ctx context.Context) error {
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
		requireEffectRefused(t, effect, rig, answer, role, takenBack, true)
	})

	t.Run("d as a with the copy a direct get reaches one write behind the leader: superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		restore := holdRoleCopyBehind(t, rig.registry, role)
		defer restore()
		landed := interleaveClaimRead(t, rig.registry, rig.other, role, func(ctx context.Context) error {
			return grantEpochRole(ctx, rig.other, epochRouteOther, secondProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireCopyBehind(t, rig.registry, epochRouteHolder, epochRouteOther)
		requireEffectRefused(t, effect, rig, answer, role, landed(), false)
	})

	t.Run("e released and claimed again, then the effect from before the release while the direct copy holds the marker: superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := rig.registry.Remove(ctx, epochRouteHolder, []string{epochLane(role)}, store.RoleReleaseAuthority{ClientInstanceID: holdingProcess}, nil); err != nil {
			t.Fatalf("release %s: %v", role, err)
		}
		if released := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(released, store.RoleClaim{}) {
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

		requireEffectRefused(t, effect, rig, answer, role, claimedAgain, true)
	})
}

// A heartbeat that changes only its holder_epochs keeps the unchanged path (holder_epochs is a
// field whose change is no change of the registration, subscribeFieldClasses), whose renewal weighs
// the epochs it states as the full path's does. Each row keeps the session's registration on a
// listener with a known-session store, so its heartbeats take that path by registerOnWire's two
// oracles, and sends a heartbeat stating an older epoch than the session's claim carries: the
// answer refuses the role superseded, the heartbeat sends one leader read of the claim and no
// write of it, and the claim stands at its revision. In the first row the claim is the one the
// session's process took; in the second, a claim that names no process, which the full
// registration after it adopts, so the adoption's raise lies between the two heartbeats, and the
// heartbeat states the epoch before it. In each, a heartbeat stating the claim's own epoch renews
// it and answers no role_refusals.
//
// It runs as a subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
func runUnchangedHeartbeatStatedEpochRows(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a claim of the session's process", unchangedEpochRowOwnClaim},
		{"an adoption between the two heartbeats", unchangedEpochRowAdoption},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// unchangedEpochRowOwnClaim is the row of a claim the session's process took through POST
// /v1/roles/set.
func unchangedEpochRowOwnClaim(t *testing.T) {
	const role = "epoch-unchanged-own"
	c := newQuietCauseCase(t, causeRigConfig{})
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_unchanged_own", "notifications.team.epoch")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	claim, err := json.Marshal(map[string]string{"session_id": s.id, "role": role, "client_instance_id": holdingProcess})
	if err != nil {
		t.Fatal(err)
	}
	c.a.postOK(t, "/v1/roles/set", string(claim))
	c.register(t, s, "the registration after the claim of "+role, wantFullPath)
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	before := epochLeaderClaim(t, registry, role)
	if before.HolderSessionID != s.id || before.ClientInstanceID != holdingProcess || before.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s's process %s at an epoch above 1, so the row tests nothing", before, role, s.id, holdingProcess)
	}
	requireUnchangedHeartbeatRefused(t, c, s, role, before.HolderEpoch()-1, before)
	requireUnchangedHeartbeatRenews(t, c, s, role, before)
}

// unchangedEpochRowAdoption is the row of a claim that names no process (causeClaim), at E0, which
// the full registration after it adopts for the session's process at a raised epoch.
func unchangedEpochRowAdoption(t *testing.T) {
	const role = "epoch-unchanged-adopted"
	c := newQuietCauseCase(t, causeRigConfig{})
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_unchanged_adopted", "notifications.team.epoch")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	causeClaim(t, c.a, s, role)
	claimed := epochLeaderClaim(t, registry, role)
	if claimed.HolderSessionID != s.id || claimed.ClientInstanceID != "" || claimed.HolderEpoch() == 0 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s naming no process at an epoch, so the row tests nothing", claimed, role, s.id)
	}
	c.register(t, s, "the registration after the claim of "+role+", which adopts it", wantFullPath)
	adopted := epochLeaderClaim(t, registry, role)
	if adopted.HolderSessionID != s.id || adopted.ClientInstanceID != holdingProcess || adopted.HolderEpoch() <= claimed.HolderEpoch() {
		t.Fatalf("UNKNOWN: after the adoption the leader holds %+v for %s, not a claim of %s's process %s at an epoch above %d, so no adoption lies between the heartbeats",
			adopted, role, s.id, holdingProcess, claimed.HolderEpoch())
	}
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	before := epochLeaderClaim(t, registry, role)
	requireUnchangedHeartbeatRefused(t, c, s, role, claimed.HolderEpoch(), before)
	requireUnchangedHeartbeatRenews(t, c, s, role, before)
}

// requireUnchangedHeartbeatRefused sends s's heartbeat stating stated for role, which must take
// the unchanged path, be refused superseded and write nothing: one leader read of role's claim and
// no write of it, and the leader still holding before at its revision.
func requireUnchangedHeartbeatRefused(t *testing.T, c *causeCase, s *causeSession, role string, stated uint64, before store.RoleClaim) {
	t.Helper()
	kept := s.body
	defer func() { s.body = kept }()
	s.body = kept.with("holder_epochs", map[string]uint64{role: stated})
	what := fmt.Sprintf("the unchanged heartbeat stating epoch %d for %s, whose claim carries %d", stated, role, before.HolderEpoch())
	answer, _ := requireHeartbeatRequests(t, c, s, what, statedHeartbeatRequests(s.id, []string{role}, nil))
	if want := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}; !slices.Equal(heartbeatRefusals(t, what, answer), want) {
		t.Errorf("%s answered %s, want role_refusals %+v", what, strings.TrimSpace(answer.raw), want)
	}
	if after := epochLeaderClaim(t, c.a.harness.registry, role); !reflect.DeepEqual(after, before) {
		t.Errorf("after %s the leader holds %+v for %s, want %+v at its revision: a refused renewal writes nothing", what, after, role, before)
	}
}

// requireUnchangedHeartbeatRenews sends s's heartbeat stating the epoch of before, role's claim,
// which must take the unchanged path, renew the claim and answer no role_refusals.
func requireUnchangedHeartbeatRenews(t *testing.T, c *causeCase, s *causeSession, role string, before store.RoleClaim) {
	t.Helper()
	kept := s.body
	defer func() { s.body = kept }()
	s.body = kept.with("holder_epochs", map[string]uint64{role: before.HolderEpoch()})
	what := fmt.Sprintf("the unchanged heartbeat stating %s's epoch %d", role, before.HolderEpoch())
	answer, _ := requireHeartbeatRequests(t, c, s, what, statedHeartbeatRequests(s.id, nil, []string{role}))
	if refusals := heartbeatRefusals(t, what, answer); refusals != nil || strings.Contains(answer.raw, `"role_refusals"`) {
		t.Errorf("%s answered %s, want no role_refusals", what, strings.TrimSpace(answer.raw))
	}
	if after := epochLeaderClaim(t, c.a.harness.registry, role); after.Revision <= before.Revision || after.HolderSessionID != before.HolderSessionID ||
		after.ClientInstanceID != before.ClientInstanceID || after.HolderEpoch() != before.HolderEpoch() {
		t.Errorf("after %s the leader holds %+v for %s, want %+v renewed: a later revision, the same holder, process and epoch", what, after, role, before)
	}
}

// heartbeatRefusals is the role_refusals of answer, a registration's 200.
func heartbeatRefusals(t *testing.T, what string, answer subscribeAnswer) []listenerwire.RoleEffectRefusal {
	t.Helper()
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal([]byte(answer.raw), &registered); err != nil {
		t.Fatalf("decode the answer to %s: %v: %s", what, err, answer.raw)
	}
	return registered.RoleRefusals
}

const (
	// epochRouteEdgeSession is a session at an edge listener whose broker token lists
	// epochRouteEdgeProject alone, a project epochRouteRole, a Legion role of project PUB, does
	// not work for, and epochRouteEdgeTopic a topic of that project on its interest record.
	epochRouteEdgeSession = "ses_epoch_route_edge"
	epochRouteEdgeProject = "PRIV"
	epochRouteEdgeTopic   = "notifications.dispatch.project.PRIV"
)

// edgeHeld is a request's context as an edge listener admits a request on a broker token of
// session listing projects (apiAuth: withBrokerCaller, then withEdgeHold), so every rule of the
// edge holds the request to those projects (heldProjects).
func edgeHeld(t *testing.T, session string, projects ...string) context.Context {
	t.Helper()
	caller := ciphertoken.Caller{Session: session, Person: "edge@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: projects}
	return withEdgeHold(withBrokerCaller(context.Background(), caller), epochRouteLogger(t))
}

// At an edge listener holder_epochs is held to the projects of the request's token, as each role
// a request claims or reads there is (edgeRoleRefusal): a role it names that works for none of
// them is dropped before the store reads anything, and gets today's checks and today's answer. A
// stated epoch the store read for such a role would be refused superseded over a claim carrying a
// later epoch, and refuse nothing over a role no record claims, which tells a session of one
// project whether another project's role is claimed and, stating one value after another, at
// which epoch. So an unsubscribe from a session of epochRouteEdgeProject naming the lane of
// epochRouteRole, another project's role, and stating an older epoch for it, under its bare name,
// under the new form naming the token's own project and under the new form naming the role's own
// project, by the session's process (a release) and by none (a hand-back), answers what the same request stating no epoch answers, whether or not
// another session holds the role, and writes nothing for the role. A role of the token's own
// project stated older at the edge is still refused superseded.
//
// It runs as the edge subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
func runEdgeUnsubscribeOfAnotherProjectsRole(t *testing.T) {
	role := epochRouteRole
	for _, row := range []struct{ name, instance string }{
		{name: "a release by the session's process", instance: secondProcess},
		{name: "a hand-back stating no process", instance: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// Each state of the role is a subtest of its own, over buckets of its own
			// (testnats.URL), so the role is claimed in one and free in the other.
			todays := make(map[bool]epochRouteAnswer, 2)
			for _, state := range []struct {
				name    string
				claimed bool
			}{
				{name: "the role claimed by another session", claimed: true},
				{name: "the role free", claimed: false},
			} {
				t.Run(state.name, func(t *testing.T) {
					rig := newEpochRouteRig(t)
					if _, err := rig.registry.Upsert(store.Interest{SessionID: epochRouteEdgeSession, MachineID: "test-machine"}, []string{epochRouteEdgeTopic}); err != nil {
						t.Fatalf("register %s's interests: %v", epochRouteEdgeSession, err)
					}
					var standing store.RoleClaim
					if state.claimed {
						standing = rig.seed(t, role)
						if standing.HolderEpoch() <= 1 {
							t.Fatalf("UNKNOWN: %s's claim carries epoch %d, not one above the stated 1, so the row tests nothing", role, standing.HolderEpoch())
						}
					}
					held := edgeHeld(t, epochRouteEdgeSession, epochRouteEdgeProject)
					send := func(epochs map[string]uint64) epochRouteAnswer {
						t.Helper()
						return rig.postOn(t, held, "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
							SessionID:        epochRouteEdgeSession,
							Topics:           lanes(false, role),
							ClientInstanceID: row.instance,
							HolderEpochs:     epochs,
						})
					}

					today := send(nil)
					requireNoRefusal(t, "the edge's unsubscribe stating no epoch", today)
					for _, name := range []string{role, epochRouteEdgeProject + "." + role, contracts.RoleProject(role) + "." + role} {
						if answer := send(map[string]uint64{name: 1}); answer.status != today.status || answer.raw != today.raw {
							t.Fatalf("the edge's unsubscribe stating epoch 1 for %s answered %d %s, want %d %s, the answer of the same request stating no epoch: a role of no project of the token gets today's answer",
								name, answer.status, answer.raw, today.status, today.raw)
						}
					}
					if after := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(after, standing) {
						t.Fatalf("after the edge's unsubscribes the leader holds %+v for %s, want %+v at its revision: they write nothing for another project's role", after, role, standing)
					}
					if state.claimed {
						rig.requireLane(t, role, true)
					}
					todays[state.claimed] = today
				})
			}
			if t.Failed() {
				return
			}
			if claimed, free := todays[true], todays[false]; claimed.status != free.status || claimed.raw != free.raw {
				t.Fatalf("the edge's unsubscribe answered %d %s with %s claimed by another session and %d %s with it free, want one answer: whether another project's role is claimed is not told at the edge",
					claimed.status, claimed.raw, role, free.status, free.raw)
			}
		})
	}

	t.Run("a role of the token's own project stated older is still refused superseded", func(t *testing.T) {
		t.Parallel()
		rig := newEpochRouteRig(t)
		before := rig.seed(t, role)

		answer := rig.postOn(t, edgeHeld(t, epochRouteHolder, contracts.RoleProject(role)), "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
			SessionID:        epochRouteHolder,
			Topics:           lanes(false, role),
			ClientInstanceID: holdingProcess,
			HolderEpochs:     map[string]uint64{role: before.HolderEpoch() - 1},
		})

		requireEffectRefused(t, epochRouteEffect{id: "the edge's release"}, rig, answer, role, before, true)
	})
}

// edgeEpochHolder is the holder of the claim one row of runEdgeStatedEpochOverAHiddenHolder states
// an epoch over, and how the edge meets it.
type edgeEpochHolder int

const (
	// edgeShownHolder is a session of the token's project, registered at the edge.
	edgeShownHolder edgeEpochHolder = iota
	// edgeHiddenHolder is a session registered elsewhere under another project.
	edgeHiddenHolder
	// edgeUnconfirmedHolder is a session the edge's cache shows under the token's project, whose
	// record the stream leader's read does not confirm, since that read does not answer.
	edgeUnconfirmedHolder
	// edgeStalledHolder is edgeUnconfirmedHolder whose leader read stalls rather than fails, so
	// only the holder test's own bound ends it.
	edgeStalledHolder
	// edgeHiddenHolderRace is a session registered elsewhere under another project, whose grant
	// of the role lands between the renewal's leader read of the reader's own claim and its write.
	edgeHiddenHolderRace
	// edgeShownHolderRace is edgeHiddenHolderRace with a holder registered elsewhere under the
	// token's project.
	edgeShownHolderRace
)

// At an edge listener a stated holder epoch is weighed only against a claim whose holder the edge
// shows the request: the request's own session, or a session whose record the stream's leader
// holds as a registration under one of the token's projects. A role of the token's own project
// whose holder the edge hides - a session registered under another project here - is one GET
// /v1/roles/<role> answers unclaimed, with no epoch; a refusal as superseded, or none, at a stated
// epoch below the claim's and at one above it, would tell the reader whether that claim exists
// and, stated at value after value, its epoch. So the reader's unsubscribe naming the role's lane
// answers byte for byte what the same request stating no epoch answers, its registration naming
// the lane answers no role_refusals and the same topics, and the claim stands as it was. A holder
// whose record the edge cannot confirm, because the leader's read does not answer, counts as one it
// hides: the same answers, no 503, and no renewal failure recorded against the reader for a claim
// it never held. So does a holder whose leader read stalls: the holder test is asked before the
// epoch is weighed, at a stated epoch above the claim's too, and its read ends at
// roleHolderReadTimeout on a bound of its own (callPastOneStalledHolderRead). The same holds where
// the claim the edge must weigh is one that landed after the renewal's leader read, over the
// reader's own claim, and whose holder the edge hides: the registration stating the reader's own
// epoch, whose write that claim beat, answers no role_refusals, and the claim that landed stands.
// Controls: over the claim of a holder the edge shows, the same unsubscribe and registration
// stating the older epoch, and the registration over a claim of such a holder that landed after
// its read, are refused superseded.
//
// It runs as an edge subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
func runEdgeStatedEpochOverAHiddenHolder(t *testing.T) {
	const reader, role = "ses_epoch_route_edge_reader", "legion-priv-priv-9-tester"
	lane := contracts.RoleTopicPrefix + role
	superseded := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}
	for _, row := range []struct {
		name, holder string
		kind         edgeEpochHolder
	}{
		{name: "a holder the edge hides", holder: "ses_epoch_route_edge_hidden", kind: edgeHiddenHolder},
		{name: "a holder whose record the edge's leader read does not confirm", holder: "ses_epoch_route_edge_unconfirmed", kind: edgeUnconfirmedHolder},
		{name: "a holder whose record the edge's leader read stalls", holder: "ses_epoch_route_edge_stalled", kind: edgeStalledHolder},
		{name: "a holder the edge hides takes the role between the renewal's read and its write", holder: "ses_epoch_route_edge_hidden_race", kind: edgeHiddenHolderRace},
		{name: "control: a holder the edge shows", holder: "ses_epoch_route_edge_shown", kind: edgeShownHolder},
		{name: "control: a holder the edge shows takes the role between the renewal's read and its write", holder: "ses_epoch_route_edge_shown_race", kind: edgeShownHolderRace},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV"})
			token := rig.personToken(reader, "PRIV")
			// The stalled row's routes run on a fake that only its driver moves, set before the
			// rig's first request, so every read before the stall answers inside its bound.
			fake := clocktest.New(time.Now())
			if row.kind == edgeStalledHolder {
				onStillClock(rig.deps, fake)
			}
			requireStatus(t, rig.subscribe(t, token, reader, lane), http.StatusOK, "the reader's registration")
			// standing is the claim the reader's requests are made over, and landed, in a race
			// row, answers the claim that landed between the renewal's read and its write.
			var standing store.RoleClaim
			var landed func() store.RoleClaim
			var began *testwait.Stream[stalledRead]
			switch row.kind {
			case edgeShownHolder:
				requireStatus(t, rig.subscribe(t, rig.personToken(row.holder, "PRIV"), row.holder), http.StatusOK, "the shown holder's registration")
				standing = mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, role)
			case edgeHiddenHolder:
				rig.placeElsewhere(t, row.holder, "PUB")
				standing = mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, role)
			case edgeUnconfirmedHolder:
				// The cache shows the holder to a PRIV token, so the edge asks the stream's
				// leader, and that read does not answer.
				rig.placeElsewhere(t, row.holder, "PRIV")
				t.Cleanup(rig.deps.sessions.SetStoredByWriterSeamForTest(row.holder, session.SessionEntry{}, false, leaderReadUnanswered(row.holder)))
				standing = mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, role)
			case edgeStalledHolder:
				rig.placeElsewhere(t, row.holder, "PRIV")
				standing = mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, role)
				began = stallSessionReads(t, rig.deps.consumers, rig.deps.sessions, row.holder)
			case edgeHiddenHolderRace, edgeShownHolderRace:
				project := "PUB"
				if row.kind == edgeShownHolderRace {
					project = "PRIV"
				}
				rig.placeElsewhere(t, row.holder, project)
				other := openEpochListenerStore(t, rig.harness.client)
				// The reader's own claim names no process, so its registration, which states
				// none, writes over it, and that write loses to the holder's grant.
				standing = mustGrantEpochRole(t, rig.deps.registry, reader, "", role)
				landed = interleaveClaimRead(t, rig.deps.registry, other, role, func(ctx context.Context) error {
					return grantEpochRole(ctx, other, row.holder, holdingProcess, role)
				})
			}
			if standing.HolderEpoch() <= 1 {
				t.Fatalf("UNKNOWN: %s's claim carries epoch %d, so no stated epoch lies below it and the row tests nothing", role, standing.HolderEpoch())
			}
			// call sends one of the reader's requests, past the stalled holder read where the
			// request states an epoch in the stalled row.
			call := func(path, body string, stated bool) *httptest.ResponseRecorder {
				t.Helper()
				if began != nil && stated {
					return callPastOneStalledHolderRead(t, rig, fake, began, http.MethodPost, token, path, body)
				}
				return rig.call(t, http.MethodPost, token, path, body)
			}
			unsubscribe := func(epochs map[string]uint64) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: reader, Topics: []string{lane}, HolderEpochs: epochs})
				if err != nil {
					t.Fatal(err)
				}
				return call("/v1/interests/unsubscribe", string(body), epochs != nil)
			}
			register := func(epochs map[string]uint64) listenerwire.SubscribeResponse {
				t.Helper()
				var body map[string]any
				if err := json.Unmarshal([]byte(consumerRegistration(reader, "epoch-1", lane)), &body); err != nil {
					t.Fatal(err)
				}
				body["holder_epochs"] = epochs
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				answer := call("/v1/interests/subscribe", string(encoded), epochs != nil)
				requireStatus(t, answer, http.StatusOK, "the reader's registration stating "+string(encoded))
				var registered listenerwire.SubscribeResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
					t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
				}
				return registered
			}
			older := map[string]uint64{role: standing.HolderEpoch() - 1}

			switch row.kind {
			case edgeShownHolder:
				refused := unsubscribe(older)
				var answer listenerwire.UnsubscribeResponse
				if err := json.Unmarshal(refused.Body.Bytes(), &answer); err != nil || refused.Code != http.StatusOK || !slices.Equal(answer.RoleRefusals, superseded) {
					t.Fatalf("the edge's unsubscribe stating epoch %d over %s's claim at %d answered %d %s, want 200 refusing %s as superseded",
						older[role], row.holder, standing.HolderEpoch(), refused.Code, refused.Body.String(), role)
				}
				if registered := register(older); !slices.Equal(registered.RoleRefusals, superseded) {
					t.Fatalf("the edge's registration stating epoch %d over %s's claim answered role_refusals %+v, want %s refused as superseded",
						older[role], row.holder, registered.RoleRefusals, role)
				}
			case edgeHiddenHolderRace, edgeShownHolderRace:
				registered := register(map[string]uint64{role: standing.HolderEpoch()})
				taken := landed()
				if taken.HolderSessionID != row.holder || taken.HolderEpoch() <= standing.HolderEpoch() {
					t.Fatalf("UNKNOWN: the claim that landed is %+v, not %s's at an epoch above the reader's %d, so the row tests nothing", taken, row.holder, standing.HolderEpoch())
				}
				want := []listenerwire.RoleEffectRefusal(nil)
				if row.kind == edgeShownHolderRace {
					want = superseded
				}
				if !slices.Equal(registered.RoleRefusals, want) {
					t.Fatalf("the edge's registration stating the reader's epoch %d, whose write %s's claim at %d beat, answered role_refusals %+v, want %+v",
						standing.HolderEpoch(), row.holder, taken.HolderEpoch(), registered.RoleRefusals, want)
				}
				standing = taken
			default:
				none := unsubscribe(nil)
				requireStatus(t, none, http.StatusOK, "the edge's unsubscribe stating no epoch")
				unstated := register(nil)
				for _, epochs := range []map[string]uint64{older, {role: standing.HolderEpoch() + 1}} {
					if answer := unsubscribe(epochs); answer.Code != none.Code || answer.Body.String() != none.Body.String() {
						t.Fatalf("the edge's unsubscribe stating %v over the claim of %s, a holder it hides, answered %d %s, want %d %s, the answer of the same request stating no epoch",
							epochs, row.holder, answer.Code, answer.Body.String(), none.Code, none.Body.String())
					}
					if registered := register(epochs); registered.RoleRefusals != nil || !slices.Equal(registered.Interest.Topics, unstated.Interest.Topics) {
						t.Fatalf("the edge's registration stating %v over the claim of %s, a holder it hides, answered role_refusals %+v and topics %v, want none and %v, the answer stating no epoch",
							epochs, row.holder, registered.RoleRefusals, registered.Interest.Topics, unstated.Interest.Topics)
					}
				}
				if failure, failed := rig.deps.registry.RenewalFailedWithin(role, reader, time.Hour); failed {
					t.Fatalf("the reader's registrations recorded a renewal failure of %s, %+v, for a claim of %s it never held", role, failure, row.holder)
				}
			}
			if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, standing) {
				t.Fatalf("after the reader's requests the leader holds %+v for %s, want %s's claim %+v at its revision: they write nothing over another session's claim", after, role, row.holder, standing)
			}
		})
	}
}

// Off the edge a broker token's stated holder epoch is kept only for a role the private rule does
// not refuse it (holderStatement, privateHold.refuses), and is weighed only against a claim whose
// holder that rule shows it (holderStatement's holder test, holderNamed): the request's own
// session, or a session the rule does not hide (privateHold.hidesSession). While PRIV is private a
// token naming only INFRA may not read PRIV's role
// (TestAPrivateProjectsRoleIsNeitherClaimedNorReadByATokenThatDoesNotNameIt), and no answer to it
// names a session of PRIV as a holder
// (TestAHolderThePrivateRuleHidesIsNamedByNoRefusalSendOrLapsedRead); a refusal as superseded, or
// none, at a stated epoch below such a claim's and at one above it, would tell the reader whether
// that claim exists and, stated at value after value, its epoch. So over a role of no project and
// over PRIV's own role, each held by PRIV's session, and over PRIV's role held by a service session
// the rule shows every reader, the reader's unsubscribe naming the role's lane answers byte for
// byte what the same request stating no epoch answers, its registration naming the lane (the role
// of no project's: the reader cannot follow PRIV's) answers no role_refusals and the same topics,
// and the claim stands as it was. Controls: with PRIV public, the same unsubscribe and registration
// stating the older epoch are refused superseded, over the role of no project held by PRIV's
// session and over PRIV's role held by the service session.
//
// It runs as a subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
func runPrivateStatedEpochOverAHiddenHolder(t *testing.T) {
	const service = "ses_epoch_route_service"
	for _, row := range []struct {
		name, role, holder string
		private, follows   bool
	}{
		{name: "a role of no project held by a session the private rule hides", role: "lead-reviewer", holder: privOwner, private: true, follows: true},
		{name: "a role of private PRIV held by PRIV's session", role: privRole, holder: privOwner, private: true},
		{name: "a role of private PRIV held by a service session the private rule shows", role: privRole, holder: service, private: true},
		{name: "control: PRIV public, so the rule hides no holder", role: "lead-reviewer", holder: privOwner, follows: true},
		{name: "control: PRIV public, so the rule refuses no role", role: privRole, holder: service, follows: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lane := contracts.RoleTopicPrefix + row.role
			rig := newPrivateRig(t)
			owner, token := rig.namedToken(privOwner, "PRIV"), rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, owner, privOwner), http.StatusOK, "PRIV's session's registration")
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1")), http.StatusOK, "the service session's registration")
			var followed []string
			if row.follows {
				followed = []string{lane}
			}
			requireStatus(t, rig.subscribe(t, token, privIntruder, followed...), http.StatusOK, "the reader's registration")
			standing := mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, row.role)
			if standing.HolderEpoch() <= 1 {
				t.Fatalf("UNKNOWN: %s's claim carries epoch %d, so no stated epoch lies below it and the row tests nothing", row.role, standing.HolderEpoch())
			}
			if row.private {
				rig.makePrivate(t, "PRIV")
			}
			unsubscribe := func(epochs map[string]uint64) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: privIntruder, Topics: []string{lane}, HolderEpochs: epochs})
				if err != nil {
					t.Fatal(err)
				}
				return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", string(body))
			}
			register := func(epochs map[string]uint64) listenerwire.SubscribeResponse {
				t.Helper()
				var body map[string]any
				if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1", lane)), &body); err != nil {
					t.Fatal(err)
				}
				body["holder_epochs"] = epochs
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))
				requireStatus(t, answer, http.StatusOK, "the reader's registration stating "+string(encoded))
				var registered listenerwire.SubscribeResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
					t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
				}
				return registered
			}
			older := map[string]uint64{row.role: standing.HolderEpoch() - 1}

			if !row.private {
				refused := unsubscribe(older)
				var answer listenerwire.UnsubscribeResponse
				if err := json.Unmarshal(refused.Body.Bytes(), &answer); err != nil || refused.Code != http.StatusOK ||
					!slices.Equal(answer.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: row.role, Reason: supersededReason}}) {
					t.Fatalf("the INFRA token's unsubscribe stating epoch %d over %s's claim at %d answered %d %s, want 200 refusing %s as superseded",
						older[row.role], row.holder, standing.HolderEpoch(), refused.Code, refused.Body.String(), row.role)
				}
				if registered := register(older); !slices.Equal(registered.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: row.role, Reason: supersededReason}}) {
					t.Fatalf("the INFRA token's registration stating epoch %d over %s's claim answered role_refusals %+v, want %s refused as superseded",
						older[row.role], row.holder, registered.RoleRefusals, row.role)
				}
			} else {
				none := unsubscribe(nil)
				requireStatus(t, none, http.StatusOK, "the INFRA token's unsubscribe stating no epoch")
				var unstated listenerwire.SubscribeResponse
				if row.follows {
					unstated = register(nil)
				}
				for _, epochs := range []map[string]uint64{older, {row.role: standing.HolderEpoch() + 1}} {
					if answer := unsubscribe(epochs); answer.Code != none.Code || answer.Body.String() != none.Body.String() {
						t.Fatalf("the INFRA token's unsubscribe stating %v over the claim of %s, a holder or role the private rule hides, answered %d %s, want %d %s, the answer of the same request stating no epoch",
							epochs, row.holder, answer.Code, answer.Body.String(), none.Code, none.Body.String())
					}
					if !row.follows {
						continue
					}
					if registered := register(epochs); registered.RoleRefusals != nil || !slices.Equal(registered.Interest.Topics, unstated.Interest.Topics) {
						t.Fatalf("the INFRA token's registration stating %v over the claim of %s, a holder the private rule hides, answered role_refusals %+v and topics %v, want none and %v, the answer stating no epoch",
							epochs, row.holder, registered.RoleRefusals, registered.Interest.Topics, unstated.Interest.Topics)
					}
				}
			}
			if after := epochLeaderClaim(t, rig.deps.registry, row.role); !reflect.DeepEqual(after, standing) {
				t.Fatalf("after the reader's requests the leader holds %+v for %s, want %s's claim %+v at its revision: they write nothing over another session's claim", after, row.role, row.holder, standing)
			}
		})
	}
}

// newPrivateOutageRig is a private rig whose copy of the private projects reads its clock at an
// offset the row moves: blind moves it past privateProjectsStale, so the copy holds no list the
// listener may act on, and see moves it back and reads the list again.
func newPrivateOutageRig(t *testing.T) (rig *privateRig, blind, see func()) {
	t.Helper()
	var offset atomic.Int64
	rig = newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
	blind = func() { offset.Store(int64(privateProjectsStale + time.Minute)) }
	see = func() {
		offset.Store(0)
		rig.read(t)
	}
	return rig, blind, see
}

// requirePrivateListOutage fails the row unless answer is the 503 private_projects_unknown with
// Retry-After: 1 of a request the private rule cannot decide (privateProjectsUnknownRefusal).
func requirePrivateListOutage(t *testing.T, answer *httptest.ResponseRecorder, what string) {
	t.Helper()
	var refusal edgeAnswer
	_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
	if answer.Code != http.StatusServiceUnavailable || refusal.Reason != privateProjectsUnknown || answer.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s answered %d %s with Retry-After %q, want 503 %s with Retry-After: 1",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), answer.Header().Get("Retry-After"), privateProjectsUnknown)
	}
}

// While the listener cannot read which projects are private, a broker token's stated holder epoch
// for a role of a project the token does not name is answered 503 private_projects_unknown with
// Retry-After: 1 on the registration (E1) and on each kind of unsubscribe (E2 to E4), and the
// request writes nothing: the listener cannot tell whether the stated effect is stale, so it makes
// no refusal as superseded and no effect without one. The role is PUB's (epochRouteRole), the
// token names INFRA alone, and the claim is the token's own session's, which the private rule keeps
// through the outage (privateHold.holdsRole). Each row requires the claim as it stood, at its
// revision, and on an unsubscribe its lane topic still on the session's record; in the mixed row,
// one release that also states an INFRA role at its claim's epoch, that claim and its lane stand
// too. The registration's claim is one no row of the session names, so the hold's own outage 503
// for a PUB lane on the row does not answer first. Positive rows: during the outage a role of no
// project and an INFRA role stated older are refused superseded in a 200, and the PUB role stated
// as 0 or null is released as by a request stating no epoch; once the list reads again the PUB
// role stated older is refused superseded.
//
// It runs as a subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
func runPrivateStatedEpochWhileTheListIsUnreadable(t *testing.T) {
	const role, infraRole, noProjectRole, standIn = epochRouteRole, "legion-infra-infra-3-architect", "lead-reviewer", "ses_epoch_route_stand_in"
	// seed registers the INFRA token's session's interests and grants it role under
	// holdingProcess, as the route rig's seed does, and answers the claim the leader then holds.
	seed := func(t *testing.T, rig *privateRig, role string) store.RoleClaim {
		t.Helper()
		if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
			t.Fatalf("register %s's interests: %v", privIntruder, err)
		}
		claim := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, role)
		if claim.HolderSessionID != privIntruder || claim.HolderEpoch() <= 1 {
			t.Fatalf("UNKNOWN: the grant of %s left %+v, not a claim of %s carrying an epoch above 1, so the row tests nothing", role, claim, privIntruder)
		}
		return claim
	}
	// stood fails the row unless the leader holds before for role at its revision and, where
	// laned, the session's record still carries role's lane topic: the request wrote nothing.
	stood := func(t *testing.T, rig *privateRig, role string, before store.RoleClaim, laned bool) {
		t.Helper()
		if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, before) {
			t.Fatalf("after the request the leader holds %+v for %s, want %+v at its revision: a request answered 503 writes nothing", after, role, before)
		}
		if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); laned && !slices.Contains(topics, epochLane(role)) {
			t.Fatalf("after the request %s's record holds %v, want %s still there", privIntruder, topics, epochLane(role))
		}
	}
	// unsubscribe is the INFRA token's POST /v1/interests/unsubscribe by the process instance
	// names, naming topics, with holder_epochs set to epochs, whose values may be JSON null.
	unsubscribe := func(t *testing.T, rig *privateRig, token, instance string, topics []string, epochs map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: privIntruder, Topics: topics, ClientInstanceID: instance})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(encoded, &body); err != nil {
			t.Fatal(err)
		}
		body["holder_epochs"] = epochs
		if encoded, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
		return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", string(encoded))
	}
	// refusals is the role_refusals of answer, an unsubscribe's 200.
	refusals := func(t *testing.T, answer *httptest.ResponseRecorder, what string) []listenerwire.RoleEffectRefusal {
		t.Helper()
		requireStatus(t, answer, http.StatusOK, what)
		var decoded listenerwire.UnsubscribeResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("decode %s's answer %s: %v", what, answer.Body.String(), err)
		}
		return decoded.RoleRefusals
	}

	t.Run("E1", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		// A claim whose lane topic is on no row of the session, as a grant through another
		// listener whose row write was lost leaves it: granted to a stand-in, then written again
		// naming the session.
		granted := mustGrantEpochRole(t, rig.deps.registry, standIn, holdingProcess, role)
		granted.HolderSessionID = privIntruder
		record, err := json.Marshal(granted)
		if err != nil {
			t.Fatalf("encode %s's claim: %v", role, err)
		}
		if _, err := registryRoleKV(t, rig.deps.registry).Put(role, record); err != nil {
			t.Fatalf("store %s's claim for %s: %v", role, privIntruder, err)
		}
		testwait.Eventually(t, "the role claim copy to name "+privIntruder+"'s claim of "+role, func() bool {
			held, err := rig.deps.registry.RolesHeldBy(privIntruder)
			return err == nil && slices.Contains(held, role)
		})
		before := epochLeaderClaim(t, rig.deps.registry, role)
		if before.HolderSessionID != privIntruder || before.HolderEpoch() != granted.HolderEpoch() || before.HolderEpoch() <= 1 ||
			slices.Contains(epochRecordTopics(t, rig.deps.registry, privIntruder), epochLane(role)) {
			t.Fatalf("UNKNOWN: the leader holds %+v for %s and %s's record names %v, not a claim of %s at epoch %d that no row names, so the row tests nothing",
				before, role, privIntruder, epochRecordTopics(t, rig.deps.registry, privIntruder), privIntruder, granted.HolderEpoch())
		}
		blind()
		var body map[string]any
		if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
			t.Fatal(err)
		}
		body["client_instance_id"] = holdingProcess
		body["holder_epochs"] = map[string]uint64{role: before.HolderEpoch() - 1}
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}

		answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))

		requirePrivateListOutage(t, answer, "the registration stating an older epoch for "+role)
		stood(t, rig, role, before, false)
	})
	for _, kind := range []struct {
		id, instance string
		named        bool
	}{
		{id: "E2", instance: holdingProcess, named: true},
		{id: "E3", instance: "", named: true},
		{id: "E4", instance: holdingProcess},
	} {
		t.Run(kind.id, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			before := seed(t, rig, role)
			var topics []string
			if kind.named {
				topics = lanes(false, role)
			}
			blind()

			answer := unsubscribe(t, rig, token, kind.instance, topics, map[string]any{role: before.HolderEpoch() - 1})

			requirePrivateListOutage(t, answer, kind.id+" stating an older epoch for "+role)
			stood(t, rig, role, before, true)
		})
	}
	t.Run("mixed: E2 stating an older epoch for the unnamed project's role and the claim's epoch for INFRA's", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		pub, infra := seed(t, rig, role), seed(t, rig, infraRole)
		blind()

		answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, role, infraRole), map[string]any{role: pub.HolderEpoch() - 1, infraRole: infra.HolderEpoch()})

		requirePrivateListOutage(t, answer, "E2 stating an older epoch for "+role+" and the claim's for "+infraRole)
		stood(t, rig, role, pub, true)
		stood(t, rig, infraRole, infra, true)
	})
	t.Run("positive: during the outage a role of no project or of the token's own project stated older is refused superseded", func(t *testing.T) {
		t.Parallel()
		rig, blind, _ := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		claims := map[string]store.RoleClaim{noProjectRole: seed(t, rig, noProjectRole), infraRole: seed(t, rig, infraRole)}
		blind()
		for _, stated := range []string{noProjectRole, infraRole} {
			what := "E2 stating an older epoch for " + stated + " during the outage"
			answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, stated), map[string]any{stated: claims[stated].HolderEpoch() - 1})
			if got, want := refusals(t, answer, what), []listenerwire.RoleEffectRefusal{{Role: stated, Reason: supersededReason}}; !slices.Equal(got, want) {
				t.Fatalf("%s answered role_refusals %+v, want %+v", what, got, want)
			}
			stood(t, rig, stated, claims[stated], true)
		}
	})
	for _, epoch := range []struct {
		name  string
		value any
	}{{"0", uint64(0)}, {"null", nil}} {
		t.Run("positive: during the outage the unnamed project's role stated as "+epoch.name+" states no epoch", func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			seed(t, rig, role)
			blind()
			what := "E2 stating " + epoch.name + " for " + role + " during the outage"

			answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, role), map[string]any{role: epoch.value})

			if got := refusals(t, answer, what); got != nil {
				t.Fatalf("%s answered role_refusals %+v, want none", what, got)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, role); !reflect.DeepEqual(after, store.RoleClaim{}) {
				t.Fatalf("after %s the leader holds %+v, want no claim: the release frees it", what, after)
			}
			if topics := epochRecordTopics(t, rig.deps.registry, privIntruder); slices.Contains(topics, epochLane(role)) {
				t.Fatalf("after %s %s's record holds %v, want %s gone", what, privIntruder, topics, epochLane(role))
			}
		})
	}
	t.Run("positive: once the list reads again the unnamed project's role stated older is refused superseded", func(t *testing.T) {
		t.Parallel()
		rig, blind, see := newPrivateOutageRig(t)
		token := rig.namedToken(privIntruder, "INFRA")
		before := seed(t, rig, role)
		blind()
		if _, readable := rig.private.current(); readable {
			t.Fatal("UNKNOWN: the copy of the private projects still holds a list the listener may act on, so the row reads the list again after no outage")
		}
		see()
		what := "E2 stating an older epoch for " + role + " once the list reads again"

		answer := unsubscribe(t, rig, token, holdingProcess, lanes(false, role), map[string]any{role: before.HolderEpoch() - 1})

		if got, want := refusals(t, answer, what), []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}; !slices.Equal(got, want) {
			t.Fatalf("%s answered role_refusals %+v, want %+v", what, got, want)
		}
		stood(t, rig, role, before, true)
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
// JSON null or as 0, carries no epoch, and gets today's checks of session and process.
// 0 is no epoch anywhere else this change reads one: no raise gives it, a claim whose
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

// An unchanged heartbeat whose admission fence fails runs the full path in the same request, and
// each path renews the session's claims; the request still judges each epoch it states once,
// against the claim as it found it. The session's claim names no process, at E0, and is on no row
// of the session, as a claim granted through another listener whose row write was lost leaves it
// (granted to a stand-in, then written again naming the session), so the heartbeat keeps the
// unchanged path, whose renewal adopts the claim stating E0 and raises its epoch. The fence's
// leader read of the session's known-session record then fails. The answer refuses nothing, the
// claim names the process at an epoch above E0, and no line says a renewal was refused, at Debug
// or above: neither path refuses the role.
func TestAnUnchangedHeartbeatWhoseFenceFailsJudgesEachStatedEpochOnce(t *testing.T) {
	t.Parallel()
	const role, standIn = "epoch-judged-once", "ses_epoch_judged_once_stand_in"
	url := testnats.URL(t)
	reads := &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}, debugLogs: true})
	reads.open(t, url)
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_judged_once", "notifications.team.judged")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.keep(t, s)
	granted := mustGrantEpochRole(t, registry, standIn, "", role)
	granted.HolderSessionID = s.id
	record, err := json.Marshal(granted)
	if err != nil {
		t.Fatalf("encode %s's claim: %v", role, err)
	}
	if _, err := registryRoleKV(t, registry).Put(role, record); err != nil {
		t.Fatalf("store %s's claim for %s: %v", role, s.id, err)
	}
	testwait.Eventually(t, "the role claim copy to name "+s.id+"'s claim of "+role, func() bool {
		held, err := registry.RolesHeldBy(s.id)
		return err == nil && slices.Contains(held, role)
	})
	before := epochLeaderClaim(t, registry, role)
	if before.HolderSessionID != s.id || before.ClientInstanceID != "" || before.HolderEpoch() == 0 ||
		slices.Contains(epochRecordTopics(t, registry, s.id), epochLane(role)) {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s and %s's record names %v, not a claim of %s naming no process at an epoch that no row names, so the row tests nothing",
			before, role, s.id, epochRecordTopics(t, registry, s.id), s.id)
	}
	// The heartbeat's first leader read of its known-session record is its admission's, and its
	// second the fence's, after its entry write and its renewal.
	var fenced atomic.Bool
	reads.arm(s.id, func(_ context.Context, n int) error {
		if n != 2 {
			return nil
		}
		fenced.Store(true)
		return errors.New("the fence's leader read failed")
	}, nil)
	fullBefore, unchangedBefore := c.a.registrations(t)
	linesBefore := len(supersededRenewalLines(t, c.a, s.id))
	what := "the heartbeat stating " + role + "'s epoch before its adoption, whose fence fails"

	answer := c.registerBody(t, s, s.body.with("holder_epochs", map[string]uint64{role: before.HolderEpoch()}), what, wantFullPath)

	reads.disarm()
	fullAfter, unchangedAfter := c.a.registrations(t)
	if !fenced.Load() || unchangedAfter-unchangedBefore != 1 || fullAfter-fullBefore != 1 {
		t.Fatalf("UNKNOWN: %s failed its fence %t and moved envoy_listener_registrations_total unchanged by %d and full by %d, not an unchanged path whose fence failed and the full path after it, so the row tests nothing",
			what, fenced.Load(), unchangedAfter-unchangedBefore, fullAfter-fullBefore)
	}
	if refusals := heartbeatRefusals(t, what, answer); slices.ContainsFunc(refusals, func(refusal listenerwire.RoleEffectRefusal) bool { return refusal.Role == role }) {
		t.Errorf("%s answered role_refusals %+v, want none for %s: the request's own adoption refuses nothing it stated", what, refusals, role)
	}
	if after := epochLeaderClaim(t, registry, role); after.HolderSessionID != s.id || after.ClientInstanceID != holdingProcess || after.HolderEpoch() <= before.HolderEpoch() {
		t.Errorf("after %s the leader holds %+v for %s, want %s's claim naming %s at the epoch its adoption raised above %d", what, after, role, s.id, holdingProcess, before.HolderEpoch())
	}
	if lines := supersededRenewalLines(t, c.a, s.id)[linesBefore:]; len(lines) != 0 {
		t.Errorf("%s wrote the lines %q, want none: one request judges each stated epoch once, and its own adoption refuses nothing", what, lines)
	}
}

// failingClaimLeaderReads is the role bucket with each read of role's claim from the bucket
// stream's leader (NewestFromLeader, bus.LeaderReads) failed with errFailedClaimLeaderRead while
// failing holds, and answered by leader, the handle it stands in for, otherwise. Every other call
// is the bucket's own.
type failingClaimLeaderReads struct {
	natsgo.KeyValue
	leader  bus.KeyValue
	role    string
	failing *atomic.Bool
}

var errFailedClaimLeaderRead = errors.New("injected failure of a leader read of the claim")

func (kv failingClaimLeaderReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role && kv.failing.Load() {
		return nil, errFailedClaimLeaderRead
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// An unchanged heartbeat whose renewal of a role failed judged no epoch for that role, so where
// its admission fence then fails, the full path that follows in the same request judges the epoch
// against the claim it reads, as a registration on that path alone would. The session's process
// holds the role's claim at E, and the heartbeat states E-1. Each leader read of the claim between
// the heartbeat's admission and its fence fails, so the unchanged path's renewal fails, and the
// fence's leader read of the session's known-session record fails too. The answer refuses the
// role superseded, the full path writes nothing for it, so the claim the leader holds keeps its
// revision, and one line says the renewal was refused, at Info: the full path's own, since the
// unchanged path refused nothing.
func TestAnUnchangedHeartbeatWhoseRenewalAndFenceFailLeavesTheEpochToTheFullPath(t *testing.T) {
	t.Parallel()
	const role = "epoch-judged-on-the-full-path"
	url := testnats.URL(t)
	reads := &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}, debugLogs: true})
	reads.open(t, url)
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_full_path_judges", "notifications.team.full-path-judges")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	claim, err := json.Marshal(map[string]string{"session_id": s.id, "role": role, "client_instance_id": holdingProcess})
	if err != nil {
		t.Fatal(err)
	}
	c.a.postOK(t, "/v1/roles/set", string(claim))
	c.fullThenUnchanged(t, s, "the session's claim of "+role)
	before := epochLeaderClaim(t, registry, role)
	if before.HolderSessionID != s.id || before.ClientInstanceID != holdingProcess || before.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s's process %s at an epoch above 1, so the row tests nothing", before, role, s.id, holdingProcess)
	}
	stated := before.HolderEpoch() - 1
	var failing, fenced atomic.Bool
	swapRegistryRoleHandle(t, registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(failingClaimLeaderReads{KeyValue: old.Legacy(), leader: old, role: role, failing: &failing}, old.WatchHandle(), old.Streams())
	})
	// The heartbeat's first leader read of its known-session record is its admission's, and its
	// second the fence's, after its renewal, so each read of the claim between them is the
	// unchanged path's.
	reads.arm(s.id, func(_ context.Context, n int) error {
		switch n {
		case 1:
			failing.Store(true)
		case 2:
			failing.Store(false)
			fenced.Store(true)
			return errors.New("the fence's leader read failed")
		}
		return nil
	}, nil)
	fullBefore, unchangedBefore := c.a.registrations(t)
	failedBefore := c.a.logCount(errFailedClaimLeaderRead.Error(), s.id)
	linesBefore := len(supersededRenewalLines(t, c.a, s.id))
	what := fmt.Sprintf("the heartbeat stating epoch %d for %s, whose renewal of it and whose fence fail", stated, role)

	answer := c.registerBody(t, s, s.body.with("holder_epochs", map[string]uint64{role: stated}), what, wantFullPath)

	reads.disarm()
	failing.Store(false)
	fullAfter, unchangedAfter := c.a.registrations(t)
	failed := c.a.logCount(errFailedClaimLeaderRead.Error(), s.id) - failedBefore
	if !fenced.Load() || unchangedAfter-unchangedBefore != 1 || fullAfter-fullBefore != 1 || failed != 1 {
		t.Fatalf("UNKNOWN: %s failed its fence %t, moved envoy_listener_registrations_total unchanged by %d and full by %d, and wrote %d lines naming the failed read of the claim, not an unchanged path whose renewal of %s failed once and whose fence failed, and the full path after it, so the row tests nothing",
			what, fenced.Load(), unchangedAfter-unchangedBefore, fullAfter-fullBefore, failed, role)
	}
	superseded := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the unchanged path judged no epoch for %s, so the full path judges it against the claim at epoch %d", what, refusals, superseded, role, before.HolderEpoch())
	}
	if after := epochLeaderClaim(t, registry, role); after.Revision != before.Revision {
		t.Errorf("after %s the leader holds %+v for %s at revision %d, want the claim it held before at revision %d: the full path renewed a claim whose epoch is later than the one stated", what, after, role, after.Revision, before.Revision)
	}
	if lines := supersededRenewalLines(t, c.a, s.id)[linesBefore:]; len(lines) != 1 || lines[0].Level != "INFO" {
		t.Errorf("%s wrote the lines %q, want one at INFO: the full path's own refusal, which no earlier renewal of the request logged", what, lines)
	}
}

// supersededRenewalLogLine is one line the registration route wrote of a renewal refused as
// superseded (supersededRenewalLine), as a row reads it: raw is the line itself.
type supersededRenewalLogLine struct {
	raw         string
	Level       string  `json:"level"`
	Stated      *uint64 `json:"stated_holder_epoch"`
	HolderEpoch *uint64 `json:"holder_epoch"`
}

func (l supersededRenewalLogLine) String() string { return l.raw }

// supersededRenewalLines is each line rig's log holds of a renewal refused as superseded that
// names sessionID, in the order the listener wrote them.
func supersededRenewalLines(t *testing.T, rig *causeRig, sessionID string) []supersededRenewalLogLine {
	t.Helper()
	var lines []supersededRenewalLogLine
	for entry := range strings.Lines(rig.harness.logs.String()) {
		if !strings.Contains(entry, supersededRenewalLine) || !strings.Contains(entry, sessionID) {
			continue
		}
		line := supersededRenewalLogLine{raw: strings.TrimSpace(entry)}
		if err := json.Unmarshal([]byte(entry), &line); err != nil {
			t.Fatalf("decode the listener's line %s: %v", entry, err)
		}
		lines = append(lines, line)
	}
	return lines
}

// An unchanged heartbeat refused as superseded whose admission fence then fails stays refused on
// the full path that follows in the same request, which answers the refusal the unchanged path
// made: the request judged the epoch once, against the claim as it found it. The session's
// process holds the role's claim at E, and the heartbeat, whose only change is its holder_epochs,
// states E-1 for it; the fence's leader read of the session's known-session record fails. The
// answer refuses the role superseded, the leader holds the claim it held before, and the listener
// writes one line of the refusal, the unchanged path's at Debug, carrying the stated epoch and the
// epoch of the claim that refused it.
func TestAnUnchangedHeartbeatRefusedAsSupersededWhoseFenceFailsStaysRefused(t *testing.T) {
	t.Parallel()
	const role = "epoch-refused-once"
	url := testnats.URL(t)
	reads := &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}, debugLogs: true})
	reads.open(t, url)
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_refused_once", "notifications.team.refused-once")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	claim, err := json.Marshal(map[string]string{"session_id": s.id, "role": role, "client_instance_id": holdingProcess})
	if err != nil {
		t.Fatal(err)
	}
	c.a.postOK(t, "/v1/roles/set", string(claim))
	c.fullThenUnchanged(t, s, "the session's claim of "+role)
	before := epochLeaderClaim(t, registry, role)
	if before.HolderSessionID != s.id || before.ClientInstanceID != holdingProcess || before.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s's process %s at an epoch above 1, so the row tests nothing", before, role, s.id, holdingProcess)
	}
	stated := before.HolderEpoch() - 1
	// The heartbeat's first leader read of its known-session record is its admission's, and its
	// second the fence's, after its entry write and its renewal.
	var fenced atomic.Bool
	reads.arm(s.id, func(_ context.Context, n int) error {
		if n != 2 {
			return nil
		}
		fenced.Store(true)
		return errors.New("the fence's leader read failed")
	}, nil)
	fullBefore, unchangedBefore := c.a.registrations(t)
	linesBefore := len(supersededRenewalLines(t, c.a, s.id))
	what := fmt.Sprintf("the heartbeat stating epoch %d for %s, whose fence fails", stated, role)

	answer := c.registerBody(t, s, s.body.with("holder_epochs", map[string]uint64{role: stated}), what, wantFullPath)

	reads.disarm()
	fullAfter, unchangedAfter := c.a.registrations(t)
	if !fenced.Load() || unchangedAfter-unchangedBefore != 1 || fullAfter-fullBefore != 1 {
		t.Fatalf("UNKNOWN: %s failed its fence %t and moved envoy_listener_registrations_total unchanged by %d and full by %d, not an unchanged path whose fence failed and the full path after it, so the row tests nothing",
			what, fenced.Load(), unchangedAfter-unchangedBefore, fullAfter-fullBefore)
	}
	superseded := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the unchanged path refused %s, and the full path answers that refusal again", what, refusals, superseded, role)
	}
	if after := epochLeaderClaim(t, registry, role); !reflect.DeepEqual(after, before) {
		t.Errorf("after %s the leader holds %+v for %s, want %+v: a refused renewal writes nothing on either path", what, after, role, before)
	}
	if lines := supersededRenewalLines(t, c.a, s.id)[linesBefore:]; len(lines) != 1 || lines[0].Level != "DEBUG" ||
		lines[0].Stated == nil || *lines[0].Stated != stated || lines[0].HolderEpoch == nil || *lines[0].HolderEpoch != before.HolderEpoch() {
		t.Errorf("%s wrote the lines %q, want one at DEBUG, the unchanged path's, carrying stated_holder_epoch %d and holder_epoch %d: the full path answers that path's refusal again and does not log it twice",
			what, lines, stated, before.HolderEpoch())
	}
}
