//go:build testhooks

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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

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

func requireSuperseded(t *testing.T, what string, answer epochRouteAnswer, role string) {
	t.Helper()
	want := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}
	if answer.status != http.StatusOK || !slices.Equal(answer.refusals, want) {
		t.Fatalf("%s answered %d %s, want 200 with role_refusals %+v", what, answer.status, answer.raw, want)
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
		landed := rig.interleave(t, role, func(ctx context.Context) error {
			return grantEpochRole(ctx, rig.other, epochRouteOther, secondProcess, role)
		})

		answer := effect.send(t, rig, map[string]uint64{role: before.HolderEpoch()}, false, role)

		requireEffectRefused(t, effect, rig, answer, role, landed(), false)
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
		requireEffectRefused(t, effect, rig, answer, role, takenBack, true)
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

func runEdgeStatedEpochOverAHiddenHolder(t *testing.T) {
	const reader, role = "ses_epoch_route_edge_reader", "legion-priv-priv-9-tester"
	lane := contracts.RoleTopicPrefix + role
	for _, row := range []struct {
		name, holder       string
		shown, unconfirmed bool
	}{
		{name: "a holder the edge hides", holder: "ses_epoch_route_edge_hidden"},
		{name: "a holder whose record the edge's leader read does not confirm", holder: "ses_epoch_route_edge_unconfirmed", unconfirmed: true},
		{name: "control: a holder the edge shows", holder: "ses_epoch_route_edge_shown", shown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"PRIV"})
			token := rig.personToken(reader, "PRIV")
			requireStatus(t, rig.subscribe(t, token, reader, lane), http.StatusOK, "the reader's registration")
			switch {
			case row.shown:
				requireStatus(t, rig.subscribe(t, rig.personToken(row.holder, "PRIV"), row.holder), http.StatusOK, "the shown holder's registration")
			case row.unconfirmed:
				rig.placeElsewhere(t, row.holder, "PRIV")
				t.Cleanup(rig.deps.sessions.SetStoredByWriterSeamForTest(row.holder, session.SessionEntry{}, false,
					fmt.Errorf("read session %s from the bucket's stream leader: %w", row.holder, errors.New("nats: no responders available for request"))))
			default:
				rig.placeElsewhere(t, row.holder, "PUB")
			}
			standing := mustGrantEpochRole(t, rig.deps.registry, row.holder, holdingProcess, role)
			if standing.HolderEpoch() <= 1 {
				t.Fatalf("UNKNOWN: %s's claim carries epoch %d, so no stated epoch lies below it and the row tests nothing", role, standing.HolderEpoch())
			}
			unsubscribe := func(epochs map[string]uint64) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: reader, Topics: []string{lane}, HolderEpochs: epochs})
				if err != nil {
					t.Fatal(err)
				}
				return rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", string(body))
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
				answer := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", string(encoded))
				requireStatus(t, answer, http.StatusOK, "the reader's registration stating "+string(encoded))
				var registered listenerwire.SubscribeResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &registered); err != nil {
					t.Fatalf("decode the registration's answer %s: %v", answer.Body.String(), err)
				}
				return registered
			}
			older := map[string]uint64{role: standing.HolderEpoch() - 1}

			if row.shown {
				refused := unsubscribe(older)
				var answer listenerwire.UnsubscribeResponse
				if err := json.Unmarshal(refused.Body.Bytes(), &answer); err != nil || refused.Code != http.StatusOK ||
					!slices.Equal(answer.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}) {
					t.Fatalf("the edge's unsubscribe stating epoch %d over %s's claim at %d answered %d %s, want 200 refusing %s as superseded",
						older[role], row.holder, standing.HolderEpoch(), refused.Code, refused.Body.String(), role)
				}
				if registered := register(older); !slices.Equal(registered.RoleRefusals, []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}) {
					t.Fatalf("the edge's registration stating epoch %d over %s's claim answered role_refusals %+v, want %s refused as superseded",
						older[role], row.holder, registered.RoleRefusals, role)
				}
			} else {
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
