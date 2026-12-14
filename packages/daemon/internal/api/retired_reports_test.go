package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestRetiredClaimOwesNothingToItsSession(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	request := OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret}
	wrong := request
	wrong.Secret = "wrong secret"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", wrong, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("retire claim: %v", err)
	}
	if got := h.stored(token); got.State != supervise.StateRetired || got.Session != request.SessionID {
		t.Fatalf("claim after close = %+v, want retired with its session", got)
	}
	check := func(report OwedRequest) {
		t.Helper()
		recorder := h.request(http.MethodPost, "/legion/v1/claims/owed", report, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("owed = %d %s, want 200", recorder.Code, recorder.Body)
		}
		var answer OwedResponse
		decodeInto(t, recorder, &answer)
		if answer.Owes || answer.Work != "" || answer.Architect != "" {
			t.Fatalf("owed = %+v, want nothing owed", answer)
		}
	}
	check(request)
	check(wrong)
	otherSession := request
	otherSession.SessionID = "ses_other"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", otherSession, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	check(request)
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", otherSession, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	unknown := request
	unknown.ClaimToken = "legion-legion-legion-999-implementer"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", unknown, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)

	foreign, err := claim.NewToken("outside", "LEGION-999", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutClaim(h.ctx, supervise.Claim{Token: foreign, Project: "outside", Tree: "LEGION-999", Issue: "LEGION-999", Role: claim.RoleImplementer, State: supervise.StateRetired, Session: request.SessionID}); err != nil {
		t.Fatalf("store another project's retired claim: %v", err)
	}
	otherProject := request
	otherProject.ClaimToken = foreign
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", otherProject, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
}

// The boot-token outcome of a retired claim the daemon still holds is
// TestBootOutcomeOfAnInMemoryRetiredClaimNamesTheRetirement; this is the claim after its machine
// has left memory.
func TestRetiredBootOutcomeNamesRetirementAfterItsMachineLeavesMemory(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("retire claim: %v", err)
	}
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	request := claim.TurnOutcomeRequest{BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}
	recorder, _ := h.turnOutcome(request)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	// A report for another generation is not the current launch's, so the retirement is not named.
	other := request
	other.Generation = 2
	recorder, _ = h.turnOutcome(other)
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	request.BootToken = "not a boot token"
	recorder, _ = h.turnOutcome(request)
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	foreign, err := claim.NewToken("outside", "LEGION-999", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	const foreignBoot = "foreign boot token"
	if err := h.store.PutClaim(h.ctx, supervise.Claim{
		Token: foreign, Project: "outside", Tree: "LEGION-999", Issue: "LEGION-999",
		Role: claim.RoleImplementer, State: supervise.StateRetired, Generation: 1,
		BootTokenHash: supervise.HashBootToken(foreignBoot), Session: "ses_other",
	}); err != nil {
		t.Fatalf("store another project's retired claim: %v", err)
	}
	request.BootToken = foreignBoot
	recorder, _ = h.turnOutcome(request)
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	if got := h.stored(token).TurnOutcomes; len(got) != 0 {
		t.Fatalf("retired claim recorded outcomes: %+v", got)
	}
}

// The store branches of the owed read and of the boot-token outcome answer a retired claim alone. A
// live claim whose machine the daemon no longer holds keeps its refusals: the owed read from its
// recorded session with a wrong secret, and its current boot token for its own generation.
func TestALiveClaimWithNoMachineKeepsItsRefusals(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	if got := h.stored(token); got.State == supervise.StateRetired || got.Session != "ses_implementer" || got.Generation != registered.Generation {
		t.Fatalf("stored claim = %+v, want a live claim with its session at generation %d", got, registered.Generation)
	}
	owed := OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: "wrong secret"}
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", owed, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	recorder, _ := h.turnOutcome(claim.TurnOutcomeRequest{
		BootToken: boot, Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnClean,
	})
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
}

// A boot token can be replaced after it resolves but before the retired row is read.
func TestRetiredBootOutcomeDoesNotAcceptAReplacedLaunch(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("retire claim: %v", err)
	}
	h.supervisor.beforeMachine = func() {
		h.supervisor.mu.Lock()
		delete(h.supervisor.machines, token)
		h.supervisor.mu.Unlock()
		if _, err := h.store.Pool().Exec(h.ctx, `update claims set generation = 2, boot_token_hash = $2 where token = $1`,
			string(token), supervise.HashBootToken("new boot token")); err != nil {
			t.Fatalf("replace the launch: %v", err)
		}
	}
	recorder, _ := h.turnOutcome(claim.TurnOutcomeRequest{
		BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean,
	})
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
}
