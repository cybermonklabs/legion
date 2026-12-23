//go:build testhooks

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
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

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

// At an edge listener a stated holder epoch is weighed only against a claim whose holder the edge
// shows the request (epochHolderShown): the request's own session, or a session whose record the
// stream's leader holds as a registration under one of the token's projects. A role of the token's
// own project whose holder the edge hides - a session registered under another project here - is
// one GET /v1/roles/<role> answers unclaimed, with no epoch; a refusal as superseded, or none, at a
// stated epoch below the claim's and at one above it, would tell the reader whether that claim
// exists and, stated at value after value, its epoch. So the reader's unsubscribe naming the
// role's lane answers byte for byte what the same request stating no epoch answers, its
// registration naming the lane answers no role_refusals and the same topics, and the claim stands
// as it was. A holder whose record the edge cannot confirm, because the leader's read does not
// answer, counts as one it hides (epochHolderShown fails closed): the same answers, no 503, and no
// renewal failure recorded against the reader for a claim it never held. Control: over the claim
// of a holder the edge shows, the same unsubscribe and registration stating the older epoch are
// refused superseded.
//
// It runs as an edge subtest of TestEveryListedEnvoyRouteRefusesAnOlderEpochAsSuperseded.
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
				// The cache shows the holder to a PRIV token, so the edge asks the stream's
				// leader, and that read does not answer.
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

// Off the edge a broker token's stated holder epoch is kept only for a role the private rule does
// not refuse it (statedHolderEpochs, privateHold.roleRefusal), and is weighed only against a claim
// whose holder that rule shows it (epochHolderShown, holderNamed): the request's own session, or a
// session the rule does not hide (privateHold.hidesSession). While PRIV is private a token naming
// only INFRA may not read PRIV's role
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
