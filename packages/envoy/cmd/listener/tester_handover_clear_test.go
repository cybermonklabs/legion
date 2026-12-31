//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func failKnownRecordUpdates(t *testing.T, known *session.KnownSessions, sessionID string) (*atomic.Bool, *atomic.Int32) {
	t.Helper()
	armed, hits := new(atomic.Bool), new(atomic.Int32)
	probe := &bucketWriteProbe{beforeSend: func(kind, key string) error {
		if kind != "Update" || key != sessionID || !armed.Load() {
			return nil
		}
		hits.Add(1)
		return errors.New("the server failed the write of the session's known-session record")
	}}
	swapWatcherHandle(t, known, probe.wrap)
	return armed, hits
}

func TestTesterAHandoverToASuccessorWhosePrincipalClearFailedIsPendingAndCopiesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		person string
		fails  bool
		agrees bool
		copies bool
	}{
		{name: "the successor registers at order 2 as another person and its principal clear fails after the win", person: gateOther, fails: true},
		{name: "control: the successor registers at order 2 as the same person and owes no clear", person: gatePerson, copies: true},
		{name: "control: its principal clear fails and its registration at order 3 as the first person makes its entry and its record agree", person: gateOther, fails: true, agrees: true, copies: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			rig.deps.registrationBudget = listenerWaitBound(t)
			countHandoversPending(rig.deps.delivery, rig.harness.metrics)
			mail := rig.stopReplaced(t, []string{gateHeldRole})
			releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
			// With no record of the replaced session, the claim writes a pending handover record, so
			// nothing is copied before the registration at order 2; the record comes back before the sweep.
			rig.forgetKnownRecord(t, gateReplaced)

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			first := rig.personToken(gateClaimant, gatePerson)
			requireStatus(t, rig.postOn(t, first, "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 1, true)),
				http.StatusOK, "the successor's registration at order 1 as "+gatePerson)
			rig.claimOn(t, first)
			received := rig.watch(t, taker, gateClaimant, gateRole)
			if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
				t.Fatalf("UNKNOWN: the claim naming %s stored %d handover records from it to %s, want the pending one", gateReplaced, n, gateClaimant)
			}
			for _, eventID := range mail.directs {
				if received[eventID] != 0 || rig.handedOverCopies(t, gateClaimant, eventID) != 0 {
					t.Fatalf("UNKNOWN: %s's unread message %s was handed to %s while %s's record was missing", gateReplaced, eventID, gateClaimant, gateReplaced)
				}
			}
			if n := rig.keptCopiesOf(t, gateHeldRole, mail.roles[gateHeldRole]); n != 0 {
				t.Fatalf("UNKNOWN: role %s's kept lane holds %d copies of %s's unread message %s while %s's record was missing", gateHeldRole, n, gateReplaced, mail.roles[gateHeldRole], gateReplaced)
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
			if tc.agrees {
				if third := rig.postOn(t, first, "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 3, true)); third.Code != http.StatusOK {
					t.Fatalf("UNKNOWN: the registration at order 3 as %s after the failed clear answered %d %s, want 200", gatePerson, third.Code, strings.TrimSpace(third.Body.String()))
				}
			}

			registerAs(t, rig.deps.known, principal, gateReplaced)
			if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
				t.Fatalf("UNKNOWN: before the sweep role %s holds %d handover records from %s to %s, want the pending one", gateRole, n, gateReplaced, gateClaimant)
			}
			pending := handoversPendingOn(t, rig.harness)
			rig.sweepPass()
			handed := rig.watch(t, taker, gateClaimant, gateRole, wantIf(tc.copies, mail.directs...)...)
			held := handoversPendingOn(t, rig.harness) - pending
			kept := rig.keptCopiesOf(t, gateHeldRole, mail.roles[gateHeldRole])
			if tc.copies {
				copiesRequireEach(t, handed, gateClaimant, mail.directs...)
				if kept == 0 {
					t.Errorf("control: after both sessions' records named %s, role %s's kept lane holds no copy of %s's unread message %s", principal, gateHeldRole, gateReplaced, mail.roles[gateHeldRole])
				}
				return
			}
			for _, eventID := range mail.directs {
				if n := handed[eventID] + rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
					t.Errorf("after %s's registration as %s answered %s, its live entry is that registration's while its known-session record still names %s, and the handover pass handed it %s's unread message %s (%d copies received or stored): the principal the failed clear left recorded authorized the handover",
						gateClaimant, tc.person, outcome, principal, gateReplaced, eventID, n)
				}
			}
			if kept != 0 {
				t.Errorf("after %s's failed principal clear, the handover pass copied %s's unread message %s of role %s to that role's kept lane (%d copies): the principal the failed clear left recorded authorized the handover",
					gateClaimant, gateReplaced, mail.roles[gateHeldRole], gateHeldRole, kept)
			}
			if held < 1 {
				t.Errorf("after %s's failed principal clear, the handover pass counted %d held handovers, want the handover held as pending while %s's live entry does not name %s",
					gateClaimant, held, gateClaimant, principal)
			}
		})
	}
}
