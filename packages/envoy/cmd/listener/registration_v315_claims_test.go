//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// claimsStep ends the test as UNKNOWN where a call that sets up the schedule answered other
// than status.
func claimsStep(t *testing.T, recorder *httptest.ResponseRecorder, status int, what string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("UNKNOWN: %s answered %s, want %d", what, claimsAnswer(recorder), status)
	}
}

func claimsAnswer(recorder *httptest.ResponseRecorder) string {
	return fmt.Sprintf("%d %s", recorder.Code, strings.TrimSpace(recorder.Body.String()))
}

// claimsHeld reads role's claim from the role bucket stream's leader through registry, and
// ends the test as UNKNOWN where the read fails. A role with no claim reads as the zero claim.
func claimsHeld(t *testing.T, registry *store.Registry, role, when string) store.RoleClaim {
	t.Helper()
	claim, err := registry.RoleClaimFromLeader(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("UNKNOWN: read %s's claim from the leader %s: %v", role, when, err)
	}
	return claim
}

// claimsClaim claims role for the interest rig's session through POST /v1/roles/set, naming
// the process instance where instance is set.
func claimsClaim(t *testing.T, rig *interestRig, role, instance string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"session_id": interestSession, "role": role}
	if instance != "" {
		body["client_instance_id"] = instance
	}
	return postInterestRequest(t, rig.mux, "/v1/roles/set", body)
}

// claimsJSON is body encoded as a request's JSON body.
func claimsJSON(t *testing.T, body map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request body %v: %v", body, err)
	}
	return string(encoded)
}

// claimsRegistration is a registration of sessionID's topics with a consumer at interest
// order order (with no order where order is 0), naming the process instance where instance is set.
func claimsRegistration(t *testing.T, sessionID string, order uint64, instance string, topics ...string) string {
	t.Helper()
	body := map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": topics,
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}
	if order > 0 {
		body["interest_order"] = order
	}
	if instance != "" {
		body["client_instance_id"] = instance
	}
	return claimsJSON(t, body)
}

// claimsBeforeRowWriteJS runs before right before the first compare-and-swap write of key's
// interest row whose value names order, then sends that write as it was asked. It counts every
// such write and notes whether the first one lost. Every other call goes to the handle it wraps.
type claimsBeforeRowWriteJS struct {
	jetstream.KeyValue
	key    string
	order  []byte
	writes *atomic.Int32
	lost   *atomic.Bool
	before func()
}

func (j claimsBeforeRowWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key != j.key || !bytes.Contains(value, j.order) {
		return j.KeyValue.Update(ctx, key, value, revision)
	}
	first := j.writes.Add(1) == 1
	if first {
		j.before()
	}
	written, err := j.KeyValue.Update(ctx, key, value, revision)
	if first && err != nil {
		j.lost.Store(true)
	}
	return written, err
}

// claimsBeforeRowWrite installs claimsBeforeRowWriteJS on registry's handle of the
// interest bucket for sessionID's row at order, and answers the count of those row writes and
// whether the first one lost its compare-and-swap.
func claimsBeforeRowWrite(t *testing.T, registry *store.Registry, sessionID string, order uint64, before func()) (*atomic.Int32, *atomic.Bool) {
	t.Helper()
	writes, lost := &atomic.Int32{}, &atomic.Bool{}
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		hooked := claimsBeforeRowWriteJS{KeyValue: current.WatchHandle(), key: sessionID, order: []byte(fmt.Sprintf(`"interest_order":%d`, order)),
			writes: writes, lost: lost, before: before}
		return bus.NewKeyValue(current.Legacy(), hooked, current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return writes, lost
}

// claimsRoleUpdates counts, while armed, each compare-and-swap update of key's role claim
// record that goes through it (a renewal's write, the order-only write a renewal makes on a claim it
// does not renew, a handed-back mark). The first runs before ahead of it, and each is refused with
// fault where fault is set. Every other call goes to the handle it wraps.
type claimsRoleUpdates struct {
	jetstream.KeyValue
	key    string
	armed  *atomic.Bool
	hits   *atomic.Int32
	before func()
	fault  error
}

func (kv claimsRoleUpdates) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == kv.key && kv.armed.Load() {
		if kv.hits.Add(1) == 1 && kv.before != nil {
			kv.before()
		}
		if kv.fault != nil {
			return 0, kv.fault
		}
	}
	return kv.KeyValue.Update(ctx, key, value, revision)
}

// claimsHookRoleUpdates installs claimsRoleUpdates, disarmed, on registry's handle of
// the role claim bucket for role. before, where set, is handed the bucket's own handle, whose
// writes do not go through the hook. It answers the switch and the count of updates it saw armed.
func claimsHookRoleUpdates(t *testing.T, registry *store.Registry, role string, fault error, before func(natsgo.KeyValue)) (*atomic.Bool, *atomic.Int32) {
	t.Helper()
	armed, hits := &atomic.Bool{}, &atomic.Int32{}
	var base bus.KeyValue
	swapRegistryRoleHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		hooked := claimsRoleUpdates{KeyValue: current.WatchHandle(), key: role, armed: armed, hits: hits, fault: fault}
		if before != nil {
			legacy := current.Legacy()
			hooked.before = func() { before(legacy) }
		}
		return bus.NewKeyValue(current.Legacy(), hooked, current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryRoleHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return armed, hits
}

// Witness for A1 of the reviewer's joint-pass findings at aef8ccfb (effect table rows U4 to U6: a
// numbered unsubscribe that names a role lane takes each named lane's claim into its snapshot at its
// decision read, before its order-only compare-and-swap D0, and releases only from that snapshot, so
// a claim a newer registration renewed and relies on stands). Schedule: on an edge listener L serving
// INFRA, a session registered at order 5 under an INFRA token follows INFRA's issues and claims
// INFRA's role on L, with or without naming its process, and its row then holds the role's lane. An
// unsubscribe of that lane at order 6 on L, naming no process or the claim's process, passes its
// decision read and writes its order alone (D0). Right after that write lands (afterRowWrite at order
// 6 on L's registry), before the unsubscribe reads any claim, a registration through another replica
// of the edge renews the claim: one at order 7, which records order 7 on it, or one with no order (an
// older listener applies a numbered call this way), which records none. The renewal goes through the
// other replica, so it waits on no lock of L's that the unsubscribe may hold. The claim must then
// still name the session and must not be handed back: a newer registration relies on it, and a
// release from the decision read's snapshot finds it moved, with an order above 6 or with no known
// order. At aef8ccfb the release reads the claim from the leader only after D0 (releaseRoleClaim),
// finds it at the revision it just read, and judges it releasable whatever order it records: an
// unsubscribe that names no process marks it handed back, and one that names the claim's process
// deletes it. A fix that still reads the claim after D0 and refuses only a known higher order fails
// the cases with no order. The answer is not asserted, since the table lets U7 answer 200 where a
// newer order is stored; an answer that is neither 200 nor 409 ends the test as UNKNOWN, since the
// release may not have run. Controls: nothing renews the claim after D0; the unsubscribe hands the
// claim back, or deletes it where it names the claim's process, and answers 200.
func TestALaneUnsubscribeLeavesAClaimANewerRegistrationRenewedAfterItsOrderWrite(t *testing.T) {
	t.Parallel()
	const infraIssues, infraRole = "notifications.dispatch.issue.INFRA.>", "legion-infra-infra-9-reviewer"
	lane := contracts.RoleTopicPrefix + infraRole
	for _, tc := range []struct {
		name     string
		session  string
		instance string
		renewal  string
	}{
		{name: "an unsubscribe that names no process, and a registration at order 7 renews the claim right after its order write", session: "ses_d0_gap_numbered_hand_back", renewal: "numbered"},
		{name: "an unsubscribe that names the claim's process, and a registration at order 7 renews the claim right after its order write", session: "ses_d0_gap_numbered_delete", instance: "instance-d0-gap", renewal: "numbered"},
		{name: "an unsubscribe that names no process, and a registration with no order renews the claim right after its order write", session: "ses_d0_gap_unordered_hand_back", renewal: "unordered"},
		{name: "an unsubscribe that names the claim's process, and a registration with no order renews the claim right after its order write", session: "ses_d0_gap_unordered_delete", instance: "instance-d0-gap", renewal: "unordered"},
		{name: "control: an unsubscribe that names no process, and nothing renews the claim after its order write", session: "ses_d0_gap_control_hand_back"},
		{name: "control: an unsubscribe that names the claim's process, and nothing renews the claim after its order write", session: "ses_d0_gap_control_delete", instance: "instance-d0-gap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA"})
			other := otherEdgeListener(t, rig)
			rig.deps.registrationBudget, other.deps.registrationBudget = listenerWaitBound(t), listenerWaitBound(t)
			token := rig.projectsToken(tc.session, "infra", "INFRA")
			claimsStep(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", claimsRegistration(t, tc.session, 5, tc.instance, infraIssues)),
				http.StatusOK, "the registration at order 5 under an INFRA token")
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			claimBody := map[string]any{"session_id": tc.session, "role": infraRole}
			if tc.instance != "" {
				claimBody["client_instance_id"] = tc.instance
			}
			claimsStep(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", claimsJSON(t, claimBody)), http.StatusOK, "the claim of "+infraRole)
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 5 || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the claim the leader holds %s's row at order %d with %v (%v), want order 5 with %s", tc.session, row.InterestOrder, row.Topics, err, lane)
			}
			before := claimsHeld(t, rig.deps.registry, infraRole, "after the claim")
			if _, known := before.RecordedOrder(); before.HolderSessionID != tc.session || before.HandedBack || before.ClientInstanceID != tc.instance || known {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v, want it held by %s for process %q, not handed back, with no known order", infraRole, before, tc.session, tc.instance)
			}
			testwait.Eventually(t, "the other replica's role copy to name "+tc.session+"'s claim of "+infraRole, func() bool {
				held, err := other.deps.registry.RolesHeldBy(tc.session)
				return err == nil && slices.Contains(held, infraRole)
			})
			var renewal string
			switch tc.renewal {
			case "numbered":
				renewal = claimsRegistration(t, tc.session, 7, tc.instance, infraIssues)
			case "unordered":
				renewal = claimsRegistration(t, tc.session, 0, tc.instance, infraIssues)
			}
			var gap struct {
				ran      bool
				order    uint64
				rowErr   error
				renewal  *httptest.ResponseRecorder
				renewed  store.RoleClaim
				claimErr error
			}
			afterRowWrite(t, rig.deps.registry, tc.session, 6, func() {
				gap.ran = true
				row, _, err := rig.deps.registry.FromLeader(context.Background(), tc.session)
				gap.order, gap.rowErr = row.InterestOrder, err
				if renewal == "" {
					return
				}
				gap.renewal = sendOnRig(other, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", token, renewal))
				gap.renewed, gap.claimErr = other.deps.registry.RoleClaimFromLeader(context.Background(), infraRole)
			})
			unsubscribe := map[string]any{"session_id": tc.session, "topics": []string{lane}, "interest_order": 6}
			if tc.instance != "" {
				unsubscribe["client_instance_id"] = tc.instance
			}
			unsubscribed := rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", claimsJSON(t, unsubscribe))
			answer := claimsAnswer(unsubscribed)
			switch {
			case !gap.ran:
				t.Fatalf("UNKNOWN: the unsubscribe of %s at order 6 (answered %s) wrote no row at order 6, so it made no order-only write a registration could follow", lane, answer)
			case gap.rowErr != nil || gap.order != 6:
				t.Fatalf("UNKNOWN: right after the unsubscribe's write at order 6 the leader holds %s's row at order %d (%v), want 6", tc.session, gap.order, gap.rowErr)
			case unsubscribed.Code != http.StatusOK && unsubscribed.Code != http.StatusConflict:
				t.Fatalf("UNKNOWN: the unsubscribe of %s at order 6 answered %s, neither 200 nor 409, so its release may not have judged the claim", lane, answer)
			}
			claim := claimsHeld(t, rig.deps.registry, infraRole, "after the unsubscribe")
			if tc.renewal == "" {
				released := claim.HolderSessionID != tc.session
				if unsubscribed.Code != http.StatusOK || (tc.instance != "" && !released) || (tc.instance == "" && !released && !claim.HandedBack) {
					t.Errorf("control: the unsubscribe of %s at order 6 answered %s and %s's claim reads %+v, want 200 and the claim handed back, or released where the unsubscribe names its process",
						lane, answer, infraRole, claim)
				}
				return
			}
			recorded, known := gap.renewed.RecordedOrder()
			switch {
			case gap.renewal.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the %s registration through the other replica right after the unsubscribe's order write answered %s, want 200 (the unsubscribe answered %s)",
					tc.renewal, claimsAnswer(gap.renewal), answer)
			case gap.claimErr != nil || gap.renewed.HolderSessionID != tc.session || gap.renewed.HandedBack || gap.renewed.Revision <= before.Revision:
				t.Fatalf("UNKNOWN: after the %s registration through the other replica %s's claim reads %+v (%v), want it held by %s above revision %d and not handed back: it did not renew the claim in the unsubscribe's window",
					tc.renewal, infraRole, gap.renewed, gap.claimErr, tc.session, before.Revision)
			case tc.renewal == "numbered" && (!known || recorded != 7):
				t.Fatalf("UNKNOWN: after the registration at order 7 %s's claim records order %d (known %t), want 7", infraRole, recorded, known)
			case tc.renewal == "unordered" && known:
				t.Fatalf("UNKNOWN: after the registration with no order %s's claim records order %d on its grant, want no known order", infraRole, recorded)
			}
			if claim.HolderSessionID != tc.session || claim.HandedBack {
				t.Errorf("the unsubscribe of %s at order 6 answered %s; right after its order write a %s registration through the other replica renewed %s's claim to revision %d (recorded order %d, known %t); the claim then reads %+v, want it held by %s and not handed back: the unsubscribe judged the claim it releases on a read after its order write, so it released a claim the newer registration relies on",
					lane, answer, tc.renewal, infraRole, gap.renewed.Revision, recorded, known, claim, tc.session)
			}
		})
	}
}

// Witness for A2 of the reviewer's joint-pass findings at aef8ccfb (effect table row S19: each plan
// of a numbered registration is a decision read, and the snapshot S its release frees claims from is
// taken again at each one). Schedule: on an edge listener L serving INFRA and PRIV, a session
// registered at order 3 under an INFRA and PRIV token follows PRIV's issues and holds no claim. A
// registration at order 5 under a PRIV token (R5) takes its decision read and its snapshot, which
// name no INFRA claim. Right before R5's first row compare-and-swap reaches the server
// (claimsBeforeRowWrite), the session claims INFRA's role through another replica of the edge,
// which merges the role's lane into the row. R5's write then loses, R5 plans again from the leader's
// row, withholds the INFRA lane its token may not follow (holdPlan) and wins. After R5's 200 the
// INFRA claim must no longer name the session: the winning plan's decision read found the role. At
// aef8ccfb the release frees claims from the first snapshot alone (releaseWon), so the claim stands
// while R5 has stripped its lane and admitted only PRIV, and the role's forwarded mail is dropped and
// acknowledged (not driven here). Control: the claim is made before R5 starts, so R5's one decision
// read finds it and its release frees it.
func TestARegistrationThatPlansAgainReleasesAClaimGrantedBeforeItsFirstRowWrite(t *testing.T) {
	t.Parallel()
	const privIssues, infraRole = "notifications.dispatch.issue.PRIV.>", "legion-infra-infra-9-reviewer"
	lane := contracts.RoleTopicPrefix + infraRole
	for _, tc := range []struct {
		name    string
		session string
		inGap   bool
	}{
		{name: "the claim is made through the other replica right before the registration's first row write", session: "ses_replan_claim_in_gap", inGap: true},
		{name: "control: the claim is made through the other replica before the registration starts", session: "ses_replan_claim_before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			other := otherEdgeListener(t, rig)
			rig.deps.registrationBudget, other.deps.registrationBudget = listenerWaitBound(t), listenerWaitBound(t)
			wide := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV")
			claimsStep(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 3, privIssues)),
				http.StatusOK, "the registration at order 3 under an INFRA and PRIV token")
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			var granted struct {
				ran      bool
				answer   *httptest.ResponseRecorder
				claim    store.RoleClaim
				claimErr error
				row      []string
				order    uint64
				rowErr   error
			}
			grant := func() {
				granted.ran = true
				granted.answer = other.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, infraRole))
				granted.claim, granted.claimErr = other.deps.registry.RoleClaimFromLeader(context.Background(), infraRole)
				row, _, err := other.deps.registry.FromLeader(context.Background(), tc.session)
				granted.row, granted.order, granted.rowErr = row.Topics, row.InterestOrder, err
			}
			if !tc.inGap {
				grant()
			}
			writes, lost := claimsBeforeRowWrite(t, rig.deps.registry, tc.session, 5, func() {
				if tc.inGap {
					grant()
				}
			})
			answer := rig.call(t, http.MethodPost, rig.projectsToken(tc.session, "narrow", "PRIV"), "/v1/interests/subscribe", orderedRegistration(t, tc.session, 5, privIssues))
			outcome := claimsAnswer(answer)
			switch {
			case !granted.ran:
				t.Fatalf("UNKNOWN: the registration at order 5 (answered %s) made no row write at order 5, so the claim was not made in its window", outcome)
			case granted.answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the claim of %s through the other replica answered %s, want 200 (the registration at order 5 answered %s)", infraRole, claimsAnswer(granted.answer), outcome)
			case granted.claimErr != nil || granted.claim.HolderSessionID != tc.session:
				t.Fatalf("UNKNOWN: after the claim through the other replica %s's claim reads %+v (%v), want %s's", infraRole, granted.claim, granted.claimErr, tc.session)
			case granted.rowErr != nil || granted.order != 3 || !slices.Contains(granted.row, lane):
				t.Fatalf("UNKNOWN: after the claim the leader holds %s's row at order %d with %v (%v), want order 3 with %s", tc.session, granted.order, granted.row, granted.rowErr, lane)
			case tc.inGap && (!lost.Load() || writes.Load() < 2):
				t.Fatalf("UNKNOWN: the registration at order 5 (answered %s) made %d row writes at order 5 and its first lost: %t; want a first write that lost to the claim's row write and a second plan's write",
					outcome, writes.Load(), lost.Load())
			case answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token answered %s, want 200", outcome)
			}
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 5 || slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the registration at order 5 the leader holds %s's row at order %d with %v (%v), want order 5 without %s", tc.session, row.InterestOrder, row.Topics, err, lane)
			}
			claim := claimsHeld(t, other.deps.registry, infraRole, "after the registration at order 5")
			switch {
			case claim.HolderSessionID != tc.session:
			case !tc.inGap:
				t.Errorf("control: the registration at order 5 under a PRIV token answered %s, and %s's claim, made before it started, still names %s: %+v", outcome, infraRole, tc.session, claim)
			default:
				t.Errorf("the registration at order 5 under a PRIV token answered %s after its first row write lost to the claim of %s through the other replica and its second plan withheld %s; the claim still names %s (%+v): the release freed claims from the snapshot of the first decision read, not the winning plan's, so the session holds a role of a project its token does not list",
					outcome, infraRole, lane, tc.session, claim)
			}
		})
	}
}

// Witness for A3 of the reviewer's joint-pass findings at aef8ccfb (effect table rows S5c and S5d:
// a numbered registration refused for a private project's topic drops the refused stored topics with
// an order-checked removal, then releases the refused project's claims from its snapshot S). Schedule:
// on a listener where PRIV is private, a session registered under an INFRA and PRIV token follows an
// INFRA topic and PRIV's issues and claims PRIV's role, whose lane its row then holds; no registration
// records an order on that claim's grant. A registration at order 5 under an INFRA token naming PRIV's
// issues is refused 403, and the claim of PRIV's role must no longer name the session. At aef8ccfb the
// drop calls RemoveOrdered with an empty RoleReleaseAuthority (dropRefusedStored), which names no
// process and is not a force, so it hands the claim back, keeps the lane, and moves the claim's
// revision; S's release then finds the claim moved with no known order and leaves it standing, handed
// back and no longer renewed. Controls: a registration at order 4 under the INFRA and PRIV token
// recorded order 4 on the claim's grant, so S's release reads a known order below 5 and frees the
// claim; and a refusal with no order takes main's path, which releases before it drops.
func TestAPrivateTopicRefusalReleasesTheRefusedProjectsClaimRatherThanHandingItBack(t *testing.T) {
	t.Parallel()
	const own = "notifications.dispatch.issue.INFRA.INFRA-11.comment.created"
	lane := contracts.RoleTopicPrefix + privRole
	for _, tc := range []struct {
		name     string
		session  string
		order    uint64
		recorded bool
	}{
		{name: "a refusal at order 5 of a session whose claim no registration recorded an order on", session: "ses_private_drop_unknown_order", order: 5},
		{name: "control: a refusal at order 5 of a session whose claim a registration at order 4 recorded its order on", session: "ses_private_drop_known_order", order: 5, recorded: true},
		{name: "control: a refusal with no order", session: "ses_private_drop_no_order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.makePrivate(t, "PRIV")
			both, infra := rig.projectsToken(tc.session, "both", "INFRA", "PRIV"), rig.projectsToken(tc.session, "infra", "INFRA")
			first := uint64(4)
			if tc.recorded {
				first = 3
			}
			claimsStep(t, rig.call(t, http.MethodPost, both, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, first, own, privTopic)),
				http.StatusOK, fmt.Sprintf("the registration at order %d under an INFRA and PRIV token", first))
			claimsStep(t, rig.claimAs(t, both, tc.session, privRole), http.StatusOK, "the claim of "+privRole+" under an INFRA and PRIV token")
			if tc.recorded {
				claimsStep(t, rig.call(t, http.MethodPost, both, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, 4, own, privTopic)),
					http.StatusOK, "the registration at order 4 under an INFRA and PRIV token")
			}
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || !slices.Contains(row.Topics, lane) || !slices.Contains(row.Topics, privTopic) {
				t.Fatalf("UNKNOWN: before the refused registration the leader holds %s's row as %v (%v), want %s and %s among its topics", tc.session, row.Topics, err, lane, privTopic)
			}
			before := claimsHeld(t, rig.deps.registry, privRole, "before the refused registration")
			recorded, known := before.RecordedOrder()
			switch {
			case before.HolderSessionID != tc.session || before.HandedBack:
				t.Fatalf("UNKNOWN: before the refused registration %s's claim reads %+v, want it held by %s and not handed back", privRole, before, tc.session)
			case tc.recorded && (!known || recorded != 4):
				t.Fatalf("UNKNOWN: after the registration at order 4 %s's claim records order %d (known %t), want 4", privRole, recorded, known)
			case !tc.recorded && known:
				t.Fatalf("UNKNOWN: %s's claim records order %d on its grant, want no known order", privRole, recorded)
			}
			refused := rig.call(t, http.MethodPost, infra, "/v1/interests/subscribe", orderedRegistrationBody(tc.session, tc.order, own, privTopic))
			outcome := claimsAnswer(refused)
			if refused.Code != http.StatusForbidden {
				t.Fatalf("UNKNOWN: the registration at order %d under an INFRA token naming %s answered %s, want the 403 of a private project's topic", tc.order, privTopic, outcome)
			}
			claim := claimsHeld(t, rig.deps.registry, privRole, "after the refused registration")
			switch {
			case claim.HolderSessionID != tc.session:
			case tc.recorded || tc.order == 0:
				t.Errorf("control: the registration at order %d under an INFRA token naming %s answered %s, and %s's claim still names %s: %+v", tc.order, privTopic, outcome, privRole, tc.session, claim)
			default:
				t.Errorf("the registration at order 5 under an INFRA token naming %s answered %s, and %s's claim, which no registration recorded an order on, still names %s (handed back %t, revision %d, was %d): the private refusal's drop ran an unsubscribe's hand-back of the claim before its snapshot release, which then left the moved claim standing",
					privTopic, outcome, privRole, tc.session, claim.HandedBack, claim.Revision, before.Revision)
			}
		})
	}
}

// Witness for A4 of the reviewer's joint-pass findings at aef8ccfb (plan v311 and effect table
// sections 4 and 5: a numbered release never deletes a claim a newer registration may rely on, and a
// writer that records no order leaves the claim's order unknown, never a known lower one). Schedule:
// on an edge listener L serving INFRA and PRIV, a session registered at order 3 under an INFRA and
// PRIV token claims INFRA's role, and a registration at order 4 under that token renews the claim and
// records order 4 on its grant. A registration at order 5 under a PRIV token (R5) takes the claim into
// its snapshot. Right after R5's row write lands (registrationHeldAfterRowWrite), a registration with
// no order under the INFRA and PRIV token, through another replica of the edge (an older listener
// applies a numbered call this way), renews the claim. R5's release then finds the claim moved since
// its snapshot, and the claim must stand: the newer registration relies on it and recorded no order.
// At aef8ccfb the unnumbered renewal copies the claim with the order 4 the older registration recorded
// on the same grant, so R5's release reads a known order below its own and deletes the claim. Control:
// no registration recorded an order on the claim's grant before the unnumbered renewal; R5's release
// reads an unknown order and leaves the claim standing.
func TestALateReleaseLeavesAClaimAnUnnumberedRegistrationRenewedOverAnOlderRecordedOrder(t *testing.T) {
	t.Parallel()
	const privIssues, infraRole = "notifications.dispatch.issue.PRIV.>", "legion-infra-infra-9-reviewer"
	for _, tc := range []struct {
		name     string
		session  string
		recorded bool
	}{
		{name: "a registration at order 4 recorded its order on the claim's grant before the unnumbered renewal", session: "ses_unordered_renewal_over_known", recorded: true},
		{name: "control: no registration recorded an order on the claim's grant before the unnumbered renewal", session: "ses_unordered_renewal_over_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA", "PRIV"})
			other := otherEdgeListener(t, rig)
			rig.deps.registrationBudget, other.deps.registrationBudget = listenerWaitBound(t), listenerWaitBound(t)
			wide := rig.projectsToken(tc.session, "wide", "INFRA", "PRIV")
			first := uint64(4)
			if tc.recorded {
				first = 3
			}
			claimsStep(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, first, privIssues)),
				http.StatusOK, fmt.Sprintf("the registration at order %d under an INFRA and PRIV token", first))
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			claimsStep(t, rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, infraRole)),
				http.StatusOK, "the claim of "+infraRole)
			if tc.recorded {
				claimsStep(t, rig.call(t, http.MethodPost, wide, "/v1/interests/subscribe", orderedRegistration(t, tc.session, 4, privIssues)),
					http.StatusOK, "the registration at order 4 under an INFRA and PRIV token")
			}
			snapped := claimsHeld(t, other.deps.registry, infraRole, "before the registration at order 5")
			recorded, known := snapped.RecordedOrder()
			switch {
			case snapped.HolderSessionID != tc.session:
				t.Fatalf("UNKNOWN: before the registration at order 5 %s's claim reads %+v, want %s's", infraRole, snapped, tc.session)
			case tc.recorded && (!known || recorded != 4):
				t.Fatalf("UNKNOWN: after the registration at order 4 %s's claim records order %d (known %t), want 4", infraRole, recorded, known)
			case !tc.recorded && known:
				t.Fatalf("UNKNOWN: %s's claim records order %d on its grant, want no known order", infraRole, recorded)
			}
			testwait.Eventually(t, "both replicas' role copies to name "+tc.session+"'s claim of "+infraRole, func() bool {
				here, hereErr := rig.deps.registry.RolesHeldBy(tc.session)
				there, thereErr := other.deps.registry.RolesHeldBy(tc.session)
				return hereErr == nil && thereErr == nil && slices.Contains(here, infraRole) && slices.Contains(there, infraRole)
			})
			narrow, body := rig.projectsToken(tc.session, "narrow", "PRIV"), orderedRegistration(t, tc.session, 5, privIssues)
			reached, release, answered := registrationHeldAfterRowWrite(t, rig, tc.session, 5, narrow, body)
			awaitHold(t, reached, answered, "the registration at order 5 under a PRIV token")
			renewal := sendOnRig(other, brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/interests/subscribe", wide, consumerRegistration(tc.session, "epoch-1", privIssues)))
			renewed, renewedErr := other.deps.registry.RoleClaimFromLeader(testwait.Context(t), infraRole)
			release()
			older := testwait.Receive(t, "the answer of the registration at order 5", answered)
			outcome := claimsAnswer(older)
			switch {
			case renewal.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration with no order through the other replica answered %s, want 200", claimsAnswer(renewal))
			case renewedErr != nil || renewed.HolderSessionID != tc.session || renewed.Revision <= snapped.Revision:
				t.Fatalf("UNKNOWN: after the registration with no order through the other replica %s's claim reads %+v (%v), want %s's above revision %d: it did not renew the claim in the window",
					infraRole, renewed, renewedErr, tc.session, snapped.Revision)
			case older.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 5 under a PRIV token answered %s, want 200, so its release may not have judged the claim", outcome)
			}
			renewedOrder, renewedKnown := renewed.RecordedOrder()
			t.Logf("the registration with no order renewed %s's claim from revision %d to %d; the claim then records order %d (known %t)", infraRole, snapped.Revision, renewed.Revision, renewedOrder, renewedKnown)
			claim := claimsHeld(t, other.deps.registry, infraRole, "after the registration at order 5")
			switch {
			case claim.HolderSessionID == tc.session:
			case !tc.recorded:
				t.Errorf("control: the registration at order 5 answered %s, and %s's claim, which a registration with no order renewed over a grant with no recorded order, reads %+v", outcome, infraRole, claim)
			default:
				t.Errorf("the registration at order 5 under a PRIV token answered %s; after its row write a registration with no order through the other replica renewed %s's claim to revision %d, which still recorded order %d (known %t) from the older registration at order 4; the claim then reads %+v: the late release read an order the renewal did not record as known and deleted a claim a newer registration relies on",
					outcome, infraRole, renewed.Revision, renewedOrder, renewedKnown, claim)
			}
		})
	}
}

// Witness for A5 of the reviewer's joint-pass findings at aef8ccfb (effect table row S29: a numbered
// registration records its order on each claim it renews, and an order-only write on a claim of the
// session it does not renew, and both land before the 200). Schedule: on one listener, a session
// registered at order 5 follows A and claims a role, whose lane its row then holds. A registration at
// order 6 renews the claim while the role bucket refuses the renewal's write, or refuses the order-only
// write on a claim another process of the session holds, or while a copy of the claim is written right
// before the renewal's one compare-and-swap (claimsHookRoleUpdates), so that write loses. The
// registration may answer a plain 200 only where the claim records order 6 on its grant; otherwise it
// answers retryable or names the role in its answer (a warning or a role refusal). At aef8ccfb the
// renewal's failure is only logged (subscribeHandler's renewRoles) and a lost compare-and-swap is a
// dropped renewal, so the call answers a plain 200 and the claim records no order 6. Control: nothing
// refuses or races the renewal; the 200 comes with order 6 recorded on the claim.
func TestANumberedRegistrationAnswersAPlain200OnlyWithItsOrderRecordedOnTheClaimsItRenews(t *testing.T) {
	t.Parallel()
	const a = "notifications.team.s29-renewal-a"
	for _, tc := range []struct {
		name     string
		role     string
		instance string
		refused  bool
		copied   bool
	}{
		{name: "the role bucket refuses the renewal's write of the claim", role: "order-renewal-refused-role", refused: true},
		{name: "the role bucket refuses the order-only write on the claim another process of the session holds", role: "order-record-refused-role", instance: "instance-other", refused: true},
		{name: "a copy of the claim is written right before the renewal's one compare-and-swap", role: "order-renewal-raced-role", copied: true},
		{name: "control: nothing refuses or races the renewal", role: "order-renewal-lands-role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lane := contracts.RoleTopicPrefix + tc.role
			control := !tc.refused && !tc.copied
			rig := newInterestRig(t)
			claimsStep(t, rig.register(t, 5, a), http.StatusOK, "the registration at order 5")
			claimsStep(t, claimsClaim(t, rig, tc.role, tc.instance), http.StatusOK, "the claim of "+tc.role)
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), interestSession); err != nil || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the claim the leader holds the session's row as %v (%v), want %s among its topics", row.Topics, err, lane)
			}
			before := claimsHeld(t, rig.deps.registry, tc.role, "after the claim")
			if before.HolderSessionID != interestSession || before.ClientInstanceID != tc.instance {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v, want it held by %s for process %q", tc.role, before, interestSession, tc.instance)
			}
			var fault error
			if tc.refused {
				fault = fmt.Errorf("the server refused the write of %s's claim record: %w", tc.role, bus.ErrRefused)
			}
			var copyRan bool
			var copyErr error
			var copyClaim func(natsgo.KeyValue)
			if tc.copied {
				copyClaim = func(legacy natsgo.KeyValue) {
					copyRan = true
					entry, err := legacy.Get(tc.role)
					if err != nil {
						copyErr = err
						return
					}
					_, copyErr = legacy.Update(tc.role, entry.Value(), entry.Revision())
				}
			}
			armed, hits := claimsHookRoleUpdates(t, rig.deps.registry, tc.role, fault, copyClaim)
			armed.Store(true)
			answer := rig.register(t, 6, a)
			armed.Store(false)
			outcome := claimsAnswer(answer)
			switch {
			case !control && hits.Load() == 0:
				t.Fatalf("UNKNOWN: the registration at order 6 (answered %s) made no write of %s's claim, so it neither renewed it nor recorded its order on it", outcome, tc.role)
			case tc.copied && (!copyRan || copyErr != nil):
				t.Fatalf("UNKNOWN: the copy of %s's claim right before the renewal's write ran %t and failed: %v", tc.role, copyRan, copyErr)
			}
			claim := claimsHeld(t, rig.deps.registry, tc.role, "after the registration at order 6")
			if claim.HolderSessionID != interestSession {
				t.Fatalf("UNKNOWN: after the registration at order 6 (answered %s) %s's claim reads %+v, want it still held by %s", outcome, tc.role, claim, interestSession)
			}
			recorded, known := claim.RecordedOrder()
			if control {
				if answer.Code != http.StatusOK || !known || recorded < 6 {
					t.Errorf("control: the registration at order 6 answered %s and %s's claim records order %d (known %t), want 200 and order 6 recorded", outcome, tc.role, recorded, known)
				}
				return
			}
			var told struct {
				Warnings     []string `json:"warnings"`
				RoleRefusals []struct {
					Role string `json:"role"`
				} `json:"role_refusals"`
			}
			_ = json.Unmarshal(answer.Body.Bytes(), &told)
			reported := answer.Code != http.StatusOK
			for _, warning := range told.Warnings {
				reported = reported || strings.Contains(warning, tc.role)
			}
			for _, refusal := range told.RoleRefusals {
				reported = reported || refusal.Role == tc.role
			}
			if !reported && (!known || recorded < 6) {
				t.Errorf("the registration at order 6 answered %s, naming neither a retry nor %s, while %s's claim records order %d (known %t), not 6 (%d writes of the claim refused or raced): the registration relies on a claim on which its order did not land before its 200",
					outcome, tc.role, tc.role, recorded, known, hits.Load())
			}
		})
	}
}
