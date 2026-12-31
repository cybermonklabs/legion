//go:build testhooks

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASuccessorThatStopsAfterAFailedPrincipalClearIsListedOnItsRecordAndHandedNothing(t *testing.T) {
	t.Parallel()
	rig := newGateRig(t)
	rig.deps.registrationBudget = listenerWaitBound(t)
	countHandoversPending(rig.deps.delivery, rig.harness.metrics)
	mail := rig.stopReplaced(t, nil)
	rig.forgetKnownRecord(t, gateReplaced)

	taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
	first := rig.personToken(gateClaimant, gatePerson)
	requireStatus(t, rig.postOn(t, first, "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 1, true)),
		http.StatusOK, "the successor's registration at order 1 as "+gatePerson)
	rig.claimOn(t, first)
	if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
		t.Fatalf("UNKNOWN: the claim naming %s stored %d handover records from it to %s, want the pending one", gateReplaced, n, gateClaimant)
	}
	ctx := testwait.Context(t)
	recorded, found, err := rig.deps.known.Read(ctx, gateClaimant)
	if err != nil || !found || !recorded.PrincipalRecorded || recorded.Principal == "" {
		t.Fatalf("UNKNOWN: after its registration as %s %s's known-session record reads %+v (found %t, %v), want a recorded principal", gatePerson, gateClaimant, recorded, found, err)
	}
	principal := recorded.Principal

	armed, _ := failKnownRecordUpdates(t, rig.deps.known, gateClaimant)
	armed.Store(true)
	second := rig.postOn(t, rig.personToken(gateClaimant, gateOther), "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 2, true))
	armed.Store(false)
	if second.Code != http.StatusServiceUnavailable || !strings.Contains(second.Body.String(), "clear the principal") {
		t.Fatalf("UNKNOWN: the registration at order 2 as %s answered %d %s, want a 503 for its failed principal clear", gateOther, second.Code, strings.TrimSpace(second.Body.String()))
	}
	registerAs(t, rig.deps.known, principal, gateReplaced)
	if answer, recorder := readSuccessors(t, rig.mux, gateReplaced); recorder.Code != http.StatusOK || len(answer.Successors) != 0 {
		t.Fatalf("UNKNOWN: while %s's live entry names %s, the successors of %s read %d %v, want none", gateClaimant, gateOther, gateReplaced, recorder.Code, answer.Successors)
	}

	rig.crash(t, gateClaimant, taker)
	rig.sessionClock.advance(session.GoneHorizon + time.Minute)
	if after, found, err := rig.deps.known.Read(ctx, gateClaimant); err != nil || !found || after.Principal != principal {
		t.Fatalf("UNKNOWN: after %s stopped its known-session record reads %+v (found %t, %v), want it still naming %s", gateClaimant, after, found, err, principal)
	}
	answer, recorder := readSuccessors(t, rig.mux, gateReplaced)
	requireStatus(t, recorder, http.StatusOK, "the successors of "+gateReplaced)
	if !slices.Equal(answer.Successors, []string{gateClaimant}) {
		t.Errorf("after %s stopped with no live entry, the successors of %s = %v, want [%s] listed on its record", gateClaimant, gateReplaced, answer.Successors, gateClaimant)
	}

	pending := handoversPendingOn(t, rig.harness)
	rig.sweepPass()
	if held := handoversPendingOn(t, rig.harness) - pending; held < 1 {
		t.Errorf("after %s stopped with no live entry, the handover pass counted %d held handovers, want the handover held as pending", gateClaimant, held)
	}
	for _, eventID := range mail.directs {
		if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
			t.Errorf("after %s stopped with no live entry, %s's own subject holds %d copies of %s's unread message %s, want none", gateClaimant, gateClaimant, n, gateReplaced, eventID)
		}
	}
}
