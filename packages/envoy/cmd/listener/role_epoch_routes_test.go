package main

import (
	"context"
	"encoding/json"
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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	epochRouteHolder      = "ses_epoch_route_holder"
	epochRouteOther       = "ses_epoch_route_other"
	epochRouteRole        = lostLaneRole
	epochRouteSecondRole  = "legion-controller"
	epochRouteJoined      = "notifications.team.epoch-joined"
	supersededReason      = "superseded"
	supersededRenewalLine = "registry refused a role claim renewal stating an older holder epoch than the claim's"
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
	t.Run("edge: an unsubscribe stating an epoch for another project's role is refused over the session's own claim alone", func(t *testing.T) {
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
	t.Run("a broker token off the edge: the session's own claim of a role the private rule refuses, stated older, is refused superseded", func(t *testing.T) {
		t.Parallel()
		runPrivateUnsubscribeOfTheSessionsOwnClaim(t)
	})
	t.Run("private list unreadable 503", func(t *testing.T) {
		t.Parallel()
		runPrivateStatedEpochWhileTheListIsUnreadable(t)
	})
	t.Run("a broker token off the edge: a stated epoch is weighed on the list the renewal reads, the project public by then", func(t *testing.T) {
		t.Parallel()
		runPrivateStatedEpochWhoseProjectTurnsPublic(t)
	})
	t.Run("a broker token off the edge: a registration that re-keys the session states an older epoch", func(t *testing.T) {
		t.Parallel()
		runRekeyingRegistrationStatesAnOlderEpoch(t)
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

func runEdgeUnsubscribeOfAnotherProjectsRole(t *testing.T) {
	role := epochRouteRole
	for _, row := range []struct{ name, instance string }{
		{name: "a release by the session's process", instance: secondProcess},
		{name: "a hand-back stating no process", instance: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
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

	for _, row := range ownClaimUnsubscribes(epochLane(role)) {
		t.Run(row.name+" of the session's own claim of another project's role stated older is refused superseded", func(t *testing.T) {
			t.Parallel()
			rig := newEpochRouteRig(t)
			stated, before := row.statedOlder(t, rig.registry, rig.seed(t, role), role)

			answer := rig.postOn(t, edgeHeld(t, epochRouteHolder, epochRouteEdgeProject), "/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
				SessionID:        epochRouteHolder,
				Topics:           row.topics,
				ClientInstanceID: row.instance,
				HolderEpochs:     map[string]uint64{role: stated},
			})

			requireEffectRefused(t, epochRouteEffect{id: "the edge's unsubscribe"}, rig, answer, role, before, true)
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

type edgeEpochHolder int

const (
	edgeShownHolder edgeEpochHolder = iota
	edgeHiddenHolder
	edgeUnconfirmedHolder
	edgeStalledHolder
	edgeHiddenHolderRace
	edgeShownHolderRace
)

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
			fake := clocktest.New(time.Now())
			if row.kind == edgeStalledHolder {
				onStillClock(rig.deps, fake)
			}
			requireStatus(t, rig.subscribe(t, token, reader, lane), http.StatusOK, "the reader's registration")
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
				standing = mustGrantEpochRole(t, rig.deps.registry, reader, "", role)
				landed = interleaveClaimRead(t, rig.deps.registry, other, role, func(ctx context.Context) error {
					return grantEpochRole(ctx, other, row.holder, holdingProcess, role)
				})
			}
			if standing.HolderEpoch() <= 1 {
				t.Fatalf("UNKNOWN: %s's claim carries epoch %d, so no stated epoch lies below it and the row tests nothing", role, standing.HolderEpoch())
			}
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

func callPastOneStalledHolderRead(t *testing.T, rig *edgeRig, fake *clocktest.Fake, began *testwait.Stream[stalledRead], method, token, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	answered := rig.callBesideStall(t, began, method, token, path, body)
	asked := method + " " + path + " " + body
	next := func(what string) stalledRead {
		t.Helper()
		return testwait.Next(t, what+" under "+asked, began, func(stalledRead) bool { return true })
	}
	read := next("the holder test's read of the holder's session to begin, or the answer")
	if read.key == "" {
		recorder := <-answered
		t.Fatalf("%s answered %d %s before any read of the holder's session: the holder test was not asked first", asked, recorder.Code, strings.TrimSpace(recorder.Body.String()))
	}
	if read.ctx == nil {
		t.Fatalf("the read of %s's session under %s reached the stalled bucket as a direct get, want the holder test's leader read", read.key, asked)
	}
	fake.Advance(roleHolderReadTimeout)
	if read.ctx.Err() == nil {
		fake.Advance(listenerSendRequestBudget)
		testwait.Receive(t, asked+" to answer once its budget ended", answered)
		t.Fatalf("the holder test's read of %s's session under %s was still under way once the routes' clock passed roleHolderReadTimeout: it is not under a bound of its own", read.key, asked)
	}
	if again := next("the answer, once the holder test's read ended"); again.key != "" {
		fake.Advance(listenerSendRequestBudget)
		testwait.Receive(t, asked+" to answer once its budget ended", answered)
		t.Fatalf("%s read %s's session again once the holder test's first read ended: the holder test answers once for each holder in a request", asked, again.key)
	}
	return <-answered
}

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

type ownClaimUnsubscribe struct {
	name, instance string
	topics         []string
	laterProcess   bool
}

func ownClaimUnsubscribes(lane string) []ownClaimUnsubscribe {
	return []ownClaimUnsubscribe{
		{name: "a release", instance: holdingProcess, topics: []string{lane}},
		{name: "a hand-back stating no process", topics: []string{lane}},
		{name: "a hand-back over a later process's claim", topics: []string{lane}, laterProcess: true},
		{name: "a deregistration", instance: holdingProcess},
	}
}

func (u ownClaimUnsubscribe) statedOlder(t *testing.T, registry *store.Registry, held store.RoleClaim, role string) (stated uint64, standing store.RoleClaim) {
	t.Helper()
	if u.laterProcess {
		return held.HolderEpoch(), mustGrantLaterEpochProcess(t, registry, held, role)
	}
	return held.HolderEpoch() - 1, held
}

func runPrivateUnsubscribeOfTheSessionsOwnClaim(t *testing.T) {
	for _, row := range ownClaimUnsubscribes(epochLane(privRole)) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the session's registration")
			held := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, privRole)
			stated, before := row.statedOlder(t, rig.deps.registry, held, privRole)
			rig.makePrivate(t, "PRIV")
			body, err := json.Marshal(listenerwire.UnsubscribeRequest{
				SessionID: privIntruder, ClientInstanceID: row.instance, Topics: row.topics,
				HolderEpochs: map[string]uint64{privRole: stated},
			})
			if err != nil {
				t.Fatal(err)
			}

			answered := rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", string(body))

			var answer listenerwire.UnsubscribeResponse
			if err := json.Unmarshal(answered.Body.Bytes(), &answer); err != nil || answered.Code != http.StatusOK ||
				!slices.Equal(answer.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: privRole, Reason: supersededReason}}) {
				t.Errorf("%s stating epoch %d over the session's own claim at %d answered %d %s, want 200 refusing %s as superseded",
					row.name, stated, before.HolderEpoch(), answered.Code, answered.Body.String(), privRole)
			}
			if after := epochLeaderClaim(t, rig.deps.registry, privRole); !reflect.DeepEqual(after, before) {
				t.Errorf("after %s the leader holds %+v for %s, want %+v at its revision", row.name, after, privRole, before)
			}
		})
	}
}

func runPrivateStatedEpochWhoseProjectTurnsPublic(t *testing.T) {
	rig := newPrivateRig(t)
	reads := &knownLeaderReads{}
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
	rig.rebuildRoutes()
	reads.open(t, rig.url)
	token := rig.namedToken(privIntruder, "INFRA")
	if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: privIntruder, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
		t.Fatalf("register %s's interests: %v", privIntruder, err)
	}
	before := mustGrantEpochRole(t, rig.deps.registry, privIntruder, holdingProcess, privRole)
	if before.HolderSessionID != privIntruder || before.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the grant of %s left %+v, not a claim of %s carrying an epoch above 1, so the row tests nothing", privRole, before, privIntruder)
	}
	rig.makePrivate(t, "PRIV")
	ctx := testwait.Context(t)
	var turned atomic.Bool
	reads.arm(privIntruder, func(_ context.Context, n int) error {
		if n != 1 {
			return nil
		}
		if err := rig.bucket.Delete("PRIV"); err != nil {
			t.Errorf("make PRIV public in the admission's read: %v", err)
			return nil
		}
		rig.private.refresh(ctx)
		if projects, readable := rig.private.current(); !readable || slices.Contains(projects, "PRIV") {
			t.Errorf("after PRIV was made public in the admission's read the copy reads %v (readable %t)", projects, readable)
			return nil
		}
		turned.Store(true)
		return nil
	}, nil)
	var body map[string]any
	if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1")), &body); err != nil {
		t.Fatal(err)
	}
	body["client_instance_id"] = holdingProcess
	body["holder_epochs"] = map[string]uint64{privRole: before.HolderEpoch() - 1}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	what := fmt.Sprintf("the registration stating epoch %d for %s, whose project turned public after the statement", before.HolderEpoch()-1, privRole)

	answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))

	reads.disarm()
	if !turned.Load() {
		t.Fatalf("UNKNOWN: %s made no admission read that turned PRIV public, so the row tests nothing", what)
	}
	requireStatus(t, answer, http.StatusOK, what)
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
		t.Fatalf("decode %s's answer %s: %v", what, answer.Body.String(), err)
	}
	if want := []listenerwire.RoleEffectRefusal{{Role: privRole, Reason: supersededReason}}; !slices.Equal(registered.RoleRefusals, want) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the renewal reads PRIV public and weighs the stated epoch against the claim's %d", what, registered.RoleRefusals, want, before.HolderEpoch())
	}
	if after := epochLeaderClaim(t, rig.deps.registry, privRole); !reflect.DeepEqual(after, before) {
		t.Errorf("after %s the leader holds %+v for %s, want %+v at its revision: a renewal refused as superseded writes nothing", what, after, privRole, before)
	}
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
