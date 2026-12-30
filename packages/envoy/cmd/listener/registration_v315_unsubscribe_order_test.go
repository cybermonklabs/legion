//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// orderRefusal answers the reason and the stored order an answer's body names: empty and 0
// where it names none.
func orderRefusal(recorder *httptest.ResponseRecorder) (string, uint64) {
	var refusal struct {
		Reason      string `json:"reason"`
		StoredOrder uint64 `json:"stored_order"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
	return refusal.Reason, refusal.StoredOrder
}

// removed answers the topics an unsubscribe's 200 names as removed.
func removed(recorder *httptest.ResponseRecorder) []string {
	var removal struct {
		Removed []string `json:"removed"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &removal)
	return removal.Removed
}

// Witness for planted fault 17 of the architect's v315 list (U5, effect table row D0: a numbered
// unsubscribe that names a role lane stores its order in an order-only compare-and-swap before it
// releases any claim, Registry.RemoveOrdered's raiseStoredOrder). Schedule: on one listener, a
// session's process instance-u5-holder registers at order 5 following A and claims a role naming
// itself, so the session's row holds the role's lane; the session's other process,
// instance-u5-other, then unsubscribes that lane alone at order 7, naming itself. The claim names
// instance-u5-holder, so the release leaves it as it stands (RoleReleaseAuthority.frees) and, a
// process being named, marks nothing handed back (handsBack); the unsubscribe removes nothing and
// answers 200 from its kept-only return, which writes no row, so D0 is the one write that stores
// order 7. The leader's row must then store order 7, and a registration at order 6, which the
// session sent before the unsubscribe and which arrives after it, must be refused 409 with
// stored_order 7. Fault 17 drops D0: the row keeps order 5, and the registration at order 6 is
// applied (200). The kept claim is a client's to reach:
// client_instance_id is the caller's own field on an unsubscribe (listenerwire.UnsubscribeRequest),
// and a session served by two plugin processes, or by a process that restarted after the old one
// claimed, names a process the claim does not. Control: a registration at order 8 after the same
// unsubscribe is applied, at the tree and under the fault.
func TestALaneUnsubscribeThatKeepsTheClaimStoresItsOrderForALaterRegistrationToBeJudgedBy(t *testing.T) {
	t.Parallel()
	const (
		a      = "notifications.team.u5-kept-lane-a"
		holder = "instance-u5-holder"
		other  = "instance-u5-other"
	)
	for _, tc := range []struct {
		name string
		role string
		next uint64
	}{
		{name: "a registration at order 6 after the unsubscribe at order 7", role: "u5-kept-lane-older-role", next: 6},
		{name: "control: a registration at order 8 after the unsubscribe at order 7", role: "u5-kept-lane-newer-role", next: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lane := contracts.RoleTopicPrefix + tc.role
			rig := newInterestRig(t)
			claimsStep(t, rig.registerAs(t, holder, 5, a), http.StatusOK, "the registration at order 5")
			claimsStep(t, claimsClaim(t, rig, tc.role, holder), http.StatusOK, "the claim of "+tc.role)
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), interestSession); err != nil || row.InterestOrder != 5 || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the claim the leader holds the session's row at order %d with %v (%v), want order 5 with %s", row.InterestOrder, row.Topics, err, lane)
			}
			before := claimsHeld(t, rig.deps.registry, tc.role, "after the claim")
			if before.HolderSessionID != interestSession || before.ClientInstanceID != holder || before.HandedBack {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v, want it held by %s for process %s, not handed back", tc.role, before, interestSession, holder)
			}
			unsubscribed := postInterestRequest(t, rig.mux, "/v1/interests/unsubscribe",
				map[string]any{"session_id": interestSession, "topics": []string{lane}, "interest_order": 7, "client_instance_id": other})
			if unsubscribed.Code != http.StatusOK || len(removed(unsubscribed)) != 0 {
				t.Fatalf("UNKNOWN: the unsubscribe of %s at order 7 naming process %s answered %s, want 200 removing nothing: it did not take the kept-only return",
					lane, other, claimsAnswer(unsubscribed))
			}
			claim := claimsHeld(t, rig.deps.registry, tc.role, "after the unsubscribe")
			if claim.HolderSessionID != interestSession || claim.HandedBack || claim.Revision != before.Revision {
				t.Fatalf("UNKNOWN: after the unsubscribe naming process %s, %s's claim reads %+v, want it unchanged at revision %d, held by %s and not handed back: the release wrote the claim",
					other, tc.role, claim, before.Revision, interestSession)
			}
			row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), interestSession)
			if err != nil || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the unsubscribe the leader holds the session's row with %v (%v), want %s still in it: the unsubscribe removed the lane", row.Topics, err, lane)
			}
			if tc.next < 7 && row.InterestOrder != 7 {
				t.Errorf("the unsubscribe of %s at order 7 naming process %s kept the claim and removed nothing, and the leader's row then stores order %d, want 7: the unsubscribe stored no order where it kept every lane it named",
					lane, other, row.InterestOrder)
			}
			next := rig.registerAs(t, holder, tc.next, a)
			answer := claimsAnswer(next)
			if tc.next > 7 {
				if next.Code != http.StatusOK {
					t.Errorf("control: after the unsubscribe at order 7 (the leader's row then stored order %d) the registration at order %d answered %s, want 200", row.InterestOrder, tc.next, answer)
				}
				return
			}
			reason, stored := orderRefusal(next)
			if next.Code != http.StatusConflict || reason != orderSupersededReason || stored != 7 {
				t.Errorf("the unsubscribe of %s at order 7 naming process %s, which kept the claim and removed nothing, left the leader's row at order %d; the registration at order %d then answered %s, want 409 %s naming stored_order 7: the unsubscribe stored no order where it kept every lane it named, so an older registration was applied after it",
					lane, other, row.InterestOrder, tc.next, answer, orderSupersededReason)
			}
		})
	}
}

// Witness for planted fault 24 of the architect's v315 list (A1(c), effect table row U7 and point 4:
// a numbered unsubscribe whose named lanes all stand returns without a row write, and where the
// leader's row then stores a higher order it is refused 409, never answered 200; Registry.RemoveOrdered's
// kept-only return reads the row from the leader, supersededAtLeader). Schedule: on an edge listener L
// serving INFRA, a session registered at order 5 under an INFRA token claims INFRA's role, naming a
// process or not, so its row holds the role's lane; L's watch of the interest bucket is then stopped
// (stopInterestWatch), so L's copy of the row lags every write another replica makes, and the session
// unsubscribes the lane at order 6 on L. Right after that unsubscribe's order-only write at order 6
// lands (afterRowWrite on L's registry), before it releases any claim, a call at order 7 through
// another replica of the edge stores the row at order 7. It is either a registration, which also
// renews the claim, so the release finds the claim moved since its snapshot to a recorded order above
// 6; or a numbered unsubscribe of the session's INFRA issues alone, which names no lane, so it makes no
// order-only write (RemoveOrdered's namesLane) and releases no claim, and its removal stores order 7
// while the claim stays as it was. After that unsubscribe the lane unsubscribe names no process, so
// its release hands the unmoved claim back, or names a process other than the claim's, so its release
// writes nothing. Every lane the unsubscribe at order 6 names stands, so it takes the kept-only return
// with order 7 at the leader, and it must answer 409 with stored_order 7, and only that: the reuse of
// A1's schedule in TestALaneUnsubscribeLeavesAClaimANewerRegistrationRenewedAfterItsOrderWrite accepts
// 200 too. The cases where only the row moves fail a fix that refuses from a re-read claim's recorded
// order, or reads the leader only after a lost claim compare-and-swap, and the stopped watch fails a
// fix that reads L's copy; each read after the call at order 7 goes through the other replica, so L's
// copy stays as it is. Fault 24 drops the kept-only return's leader read; nothing else on that return
// reads or writes the row, so the unsubscribe is answered as applied. Control: nothing lands after the
// order write; the unsubscribe, naming no process, hands the claim back, keeps the lane, and answers
// 200 from the same return, at the tree and under the fault.
func TestAKeptOnlyUnsubscribeIsRefusedWhereANewerRegistrationLandedAfterItsOrderWrite(t *testing.T) {
	t.Parallel()
	const infraIssues, infraRole = "notifications.dispatch.issue.INFRA.>", "legion-infra-infra-9-reviewer"
	lane := contracts.RoleTopicPrefix + infraRole
	for _, tc := range []struct {
		name     string
		session  string
		holder   string
		instance string
		gap      string
	}{
		{name: "an unsubscribe that names no process, and a registration at order 7 lands right after its order write", session: "ses_u7_newer_hand_back", gap: "registration"},
		{name: "an unsubscribe that names the claim's process, and a registration at order 7 lands right after its order write", session: "ses_u7_newer_delete", holder: "instance-u7", instance: "instance-u7", gap: "registration"},
		{name: "an unsubscribe that names no process, and an unsubscribe at order 7 naming no lane lands right after its order write", session: "ses_u7_row_only_hand_back", gap: "unsubscribe"},
		{name: "an unsubscribe that names a process other than the claim's, and an unsubscribe at order 7 naming no lane lands right after its order write", session: "ses_u7_row_only_other_process", holder: "instance-u7-holder", instance: "instance-u7-other", gap: "unsubscribe"},
		{name: "control: an unsubscribe that names no process, and nothing lands after its order write", session: "ses_u7_control_hand_back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeRigServing(t, []string{"INFRA"})
			other := otherEdgeListener(t, rig)
			rig.deps.registrationBudget, other.deps.registrationBudget = listenerWaitBound(t), listenerWaitBound(t)
			token := rig.projectsToken(tc.session, "infra", "INFRA")
			claimsStep(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", claimsRegistration(t, tc.session, 5, tc.holder, infraIssues)),
				http.StatusOK, "the registration at order 5 under an INFRA token")
			awaitSessionConsumerStored(t, rig.harness.client.Conn, tc.session)
			claimBody := map[string]any{"session_id": tc.session, "role": infraRole}
			if tc.holder != "" {
				claimBody["client_instance_id"] = tc.holder
			}
			claimsStep(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", claimsJSON(t, claimBody)), http.StatusOK, "the claim of "+infraRole)
			if row, _, err := rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 5 || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the claim the leader holds %s's row at order %d with %v (%v), want order 5 with %s", tc.session, row.InterestOrder, row.Topics, err, lane)
			}
			before := claimsHeld(t, rig.deps.registry, infraRole, "after the claim")
			if before.HolderSessionID != tc.session || before.HandedBack || before.ClientInstanceID != tc.holder {
				t.Fatalf("UNKNOWN: after the claim %s's claim reads %+v, want it held by %s for process %q, not handed back", infraRole, before, tc.session, tc.holder)
			}
			testwait.Eventually(t, "the other replica's role copy to name "+tc.session+"'s claim of "+infraRole, func() bool {
				held, err := other.deps.registry.RolesHeldBy(tc.session)
				return err == nil && slices.Contains(held, infraRole)
			})
			var gapPath, gapBody string
			switch tc.gap {
			case "registration":
				gapPath, gapBody = "/v1/interests/subscribe", claimsRegistration(t, tc.session, 7, tc.holder, infraIssues)
			case "unsubscribe":
				gapPath, gapBody = "/v1/interests/unsubscribe", claimsJSON(t, map[string]any{"session_id": tc.session, "topics": []string{infraIssues}, "interest_order": 7})
			}
			var gap struct {
				ran         bool
				order       uint64
				rowErr      error
				answer      *httptest.ResponseRecorder
				newerOrder  uint64
				newerTopics []string
				newerErr    error
				claim       store.RoleClaim
				claimErr    error
			}
			stopInterestWatch(rig.deps.registry)
			afterRowWrite(t, rig.deps.registry, tc.session, 6, func() {
				gap.ran = true
				row, _, err := other.deps.registry.FromLeader(context.Background(), tc.session)
				gap.order, gap.rowErr = row.InterestOrder, err
				if gapPath == "" {
					return
				}
				gap.answer = sendOnRig(other, brokerTokenRequest(t, rig.caller, http.MethodPost, gapPath, token, gapBody))
				row, _, err = other.deps.registry.FromLeader(context.Background(), tc.session)
				gap.newerOrder, gap.newerTopics, gap.newerErr = row.InterestOrder, row.Topics, err
				gap.claim, gap.claimErr = other.deps.registry.RoleClaimFromLeader(context.Background(), infraRole)
			})
			unsubscribe := map[string]any{"session_id": tc.session, "topics": []string{lane}, "interest_order": 6}
			if tc.instance != "" {
				unsubscribe["client_instance_id"] = tc.instance
			}
			unsubscribed := rig.call(t, http.MethodPost, token, "/v1/interests/unsubscribe", claimsJSON(t, unsubscribe))
			answer := claimsAnswer(unsubscribed)
			switch {
			case !gap.ran:
				t.Fatalf("UNKNOWN: the unsubscribe of %s at order 6 (answered %s) wrote no row at order 6, so it made no order-only write a call at order 7 could follow", lane, answer)
			case gap.rowErr != nil || gap.order != 6:
				t.Fatalf("UNKNOWN: right after the unsubscribe's write at order 6 the leader holds %s's row at order %d (%v), want 6", tc.session, gap.order, gap.rowErr)
			case tc.gap == "registration" && gap.answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 7 through the other replica right after the unsubscribe's order write answered %s, want 200 (the unsubscribe answered %s)",
					claimsAnswer(gap.answer), answer)
			case tc.gap != "" && (gap.newerErr != nil || gap.newerOrder != 7 || !slices.Contains(gap.newerTopics, lane)):
				t.Fatalf("UNKNOWN: after the %s at order 7 through the other replica (answered %s) the leader holds %s's row at order %d with %v (%v), want order 7 with %s: no newer order landed before the unsubscribe's kept-only return, or the lane left the row",
					tc.gap, claimsAnswer(gap.answer), tc.session, gap.newerOrder, gap.newerTopics, gap.newerErr, lane)
			case tc.gap == "unsubscribe" && (gap.claimErr != nil || gap.claim.Revision != before.Revision):
				t.Fatalf("UNKNOWN: after the unsubscribe at order 7 naming no lane through the other replica %s's claim reads %+v (%v), want it at revision %d: the call at order 7 moved the claim as well as the row",
					infraRole, gap.claim, gap.claimErr, before.Revision)
			}
			claim := claimsHeld(t, other.deps.registry, infraRole, "after the unsubscribe")
			if claim.HolderSessionID != tc.session {
				t.Fatalf("UNKNOWN: the unsubscribe of %s at order 6 answered %s and %s's claim reads %+v, want it still held by %s: the release freed the claim, so the unsubscribe did not take the kept-only return",
					lane, answer, infraRole, claim, tc.session)
			}
			if tc.gap == "unsubscribe" && tc.instance != tc.holder && claim.Revision != before.Revision {
				t.Fatalf("UNKNOWN: the unsubscribe of %s at order 6 naming process %s answered %s, and %s's claim, held for process %s, reads %+v, want it at revision %d: something wrote the claim",
					lane, tc.instance, answer, infraRole, tc.holder, claim, before.Revision)
			}
			if row, _, err := other.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || !slices.Contains(row.Topics, lane) {
				t.Fatalf("UNKNOWN: after the unsubscribe of %s at order 6 (answered %s) the leader holds %s's row with %v (%v), want %s still in it: the unsubscribe removed the lane, so it did not take the kept-only return",
					lane, answer, tc.session, row.Topics, err, lane)
			}
			if tc.gap == "" {
				if unsubscribed.Code != http.StatusOK || len(removed(unsubscribed)) != 0 {
					t.Errorf("control: with nothing landing after its order write, the unsubscribe of %s at order 6 answered %s, want 200 removing nothing", lane, answer)
				}
				return
			}
			recorded, known := gap.claim.RecordedOrder()
			reason, stored := orderRefusal(unsubscribed)
			if unsubscribed.Code != http.StatusConflict || reason != orderSupersededReason || stored != 7 {
				t.Errorf("the unsubscribe of %s at order 6 answered %s; right after its order write the %s at order 7 through the other replica stored the row at order 7 and left %s's claim at revision %d (revision %d before; recorded order %d, known %t, %v); every lane it named stood, so it took the kept-only return with order 7 at the leader, want 409 %s naming stored_order 7: the kept-only return answered a superseded unsubscribe as applied",
					lane, answer, tc.gap, infraRole, gap.claim.Revision, before.Revision, recorded, known, gap.claimErr, orderSupersededReason)
			}
		})
	}
}
