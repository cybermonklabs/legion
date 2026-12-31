//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTesterTheSuccessorsRouteListsNoSuccessorWhosePrincipalClearFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		person string
		fails  bool
	}{
		{name: "the successor registers at order 2 as another person and its principal clear fails after the win", person: gateOther, fails: true},
		{name: "control: the successor registers at order 2 as the same person and owes no clear", person: gatePerson},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			rig.deps.registrationBudget = listenerWaitBound(t)
			issuer := newClusterIssuer(t)
			dispatch := apiAuth(listenerAPIAuth{verifier: issuer.verifier, accounts: []string{testDispatchPrincipal}, logger: rig.harness.config.logger}, rig.mux)
			rig.stopReplaced(t, nil)
			// The claim names the replaced session while it has no record, as in the handover witness, so
			// it stores a pending handover record; the record comes back before Dispatch reads the route.
			rig.forgetKnownRecord(t, gateReplaced)

			startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			first := rig.personToken(gateClaimant, gatePerson)
			requireStatus(t, rig.postOn(t, first, "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 1, true)),
				http.StatusOK, "the successor's registration at order 1 as "+gatePerson)
			rig.claimOn(t, first)
			rig.awaitHandoverIdle(t, gateRole)
			if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
				t.Fatalf("UNKNOWN: the claim naming %s stored %d handover records from it to %s, want the pending one", gateReplaced, n, gateClaimant)
			}
			ctx := testwait.Context(t)
			recorded, found, err := rig.deps.known.Read(ctx, gateClaimant)
			if err != nil || !found || !recorded.PrincipalRecorded || recorded.Principal == "" {
				t.Fatalf("UNKNOWN: after its registration as %s %s's known-session record reads %+v (found %t, %v), want a recorded principal", gatePerson, gateClaimant, recorded, found, err)
			}
			principal := recorded.Principal
			before, err := rig.harness.sessions.RefreshFromLeader(ctx, gateClaimant)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's entry from the leader after its registration at order 1: %v", gateClaimant, err)
			}

			armed, hits := failKnownRecordUpdates(t, rig.deps.known, gateClaimant)
			armed.Store(tc.fails)
			second := rig.postOn(t, rig.personToken(gateClaimant, tc.person), "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 2, true))
			armed.Store(false)
			outcome := fmt.Sprintf("%d %s", second.Code, strings.TrimSpace(second.Body.String()))
			if row, _, err := rig.deps.registry.FromLeader(ctx, gateClaimant); err != nil || row.InterestOrder != 2 {
				t.Fatalf("UNKNOWN: after the registration at order 2 as %s (answered %s) the leader holds %s's row at order %d (%v), want 2: its row did not win", tc.person, outcome, gateClaimant, row.InterestOrder, err)
			}
			if !tc.fails && second.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: the registration at order 2 as %s answered %s, want 200", tc.person, outcome)
			}
			if tc.fails {
				entry, entryErr := rig.harness.sessions.RefreshFromLeader(ctx, gateClaimant)
				after, found, err := rig.deps.known.Read(ctx, gateClaimant)
				switch {
				case hits.Load() == 0 || second.Code != http.StatusServiceUnavailable || !strings.Contains(second.Body.String(), "clear the principal"):
					t.Fatalf("UNKNOWN: the registration at order 2 as %s answered %s after %d refused writes of %s's known-session record, want a 503 for its failed principal clear", tc.person, outcome, hits.Load(), gateClaimant)
				case entryErr != nil || entry.InterestOrder != 2 || entry.AdmissionToken == before.AdmissionToken || rig.harness.sessions.EntryState(entry) != session.Live:
					t.Fatalf("UNKNOWN: after the 503 the leader holds %s's entry at order %d in state %s (%v), want the live entry the registration at order 2 as %s wrote", gateClaimant, entry.InterestOrder, rig.harness.sessions.EntryState(entry), entryErr, tc.person)
				case err != nil || !found || !after.PrincipalRecorded || after.Principal != principal:
					t.Fatalf("UNKNOWN: after the 503 %s's known-session record reads %+v (found %t, %v), want it still naming %s", gateClaimant, after, found, err, principal)
				}
			}

			registerAs(t, rig.deps.known, principal, gateReplaced)
			read := httptest.NewRecorder()
			dispatch.ServeHTTP(read, bearerRequest("/v1/sessions/"+gateReplaced+"/successors", "Bearer "+issuer.token(t, testDispatchPrincipal)))
			var answer listenerwire.SessionSuccessors
			if err := json.Unmarshal(read.Body.Bytes(), &answer); read.Code != http.StatusOK || err != nil || answer.SessionID != gateReplaced {
				t.Fatalf("UNKNOWN: Dispatch's read of the successors of %s answered %d %s (%v), want 200 and the list of its successors", gateReplaced, read.Code, strings.TrimSpace(read.Body.String()), err)
			}
			listed := slices.Contains(answer.Successors, gateClaimant)
			if !tc.fails {
				if !listed {
					t.Errorf("control: after %s registered again as %s, Dispatch's read of the successors of %s answered %+v, want %s among them: both sessions last registered as %s",
						gateClaimant, tc.person, gateReplaced, answer, gateClaimant, principal)
				}
				return
			}
			if listed {
				t.Errorf("after %s's registration as %s answered %s, its live entry is that registration's while its known-session record still names %s, and Dispatch's read of the successors of %s answered %+v, naming it: the principal the failed clear left recorded links the two sessions",
					gateClaimant, tc.person, outcome, principal, gateReplaced, answer)
			}
		})
	}
}
