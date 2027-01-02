package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testUpdateRound = "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22"

func (h *harness) readyForUpdate(body claim.ReadyForUpdateRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/claims/ready-for-update", body, nil)
}

func TestReadyForUpdateTakesTheOpenRoundsAnswerAndRefusesAnother(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	registration := h.registered(boot, session)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("no machine for the implementer")
	}
	if err := machine.Handle(h.ctx, supervise.RequestReady{
		Claim: token, Generation: registration.Generation, Session: session,
	}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	round := supervise.PodUpdateOpen{Claim: token, Round: testUpdateRound, Reasons: "image"}
	if err := machine.Handle(h.ctx, round); err != nil {
		t.Fatalf("open the update round: %v", err)
	}
	answer := claim.ReadyForUpdateRequest{
		ClaimToken: token, SessionID: session, Secret: registration.Secret,
		Generation: registration.Generation, Round: testUpdateRound,
		Head: "9f1c0a7d4b2e6f8a3c5d1e7b9a0f2c4d6e8b1a35",
	}

	noRound := answer
	noRound.Round = ""
	wantRefusal(t, h.readyForUpdate(noRound), http.StatusBadRequest, "round is required")
	if c := machine.Claim(); c.UpdateSignalledAt != nil {
		t.Fatalf("claim after the answer with no round = %+v, want nothing recorded", c)
	}

	foreign := answer
	foreign.Round = supervise.PluginRoundPrefix + strconv.Itoa(DaemonAPIVersion())
	wantRefusal(t, h.readyForUpdate(foreign), http.StatusConflict,
		"ready_for_update refused: the answer names an update round this claim is not in. "+
			"It answers \""+foreign.Round+"\", and this claim is in \""+testUpdateRound+"\". "+
			"The daemon asks each role one time in each update round. "+
			"The daemon sends that ask as a message on the role's own topic. "+
			"Answer with the round that the newest such message names. "+
			"If no such message names round \""+testUpdateRound+"\", the daemon has nothing to ask you now. End your turn")
	if c := machine.Claim(); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Fatalf("claim after the answer for another round = %+v, want nothing of it recorded", c)
	}

	if recorder := h.readyForUpdate(answer); recorder.Code != http.StatusNoContent {
		t.Fatalf("the answer for the open round = %d, want 204; body %s", recorder.Code, recorder.Body)
	}
	c := machine.Claim()
	if c.UpdateSignalledAt == nil || c.UpdateHead != answer.Head {
		t.Fatalf("claim after the open round's own answer = %+v, want the answer and the head recorded", c)
	}
}

func TestReadyForUpdateRefusalNamesTheReopenedRoundTheWorkerLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	const session = "ses_implementer"
	registration := h.registered(boot, session)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("no machine for the implementer")
	}
	if err := machine.Handle(h.ctx, supervise.RequestReady{
		Claim: token, Generation: registration.Generation, Session: session,
	}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	c := h.stored(token)
	c.UpdateRound, c.UpdateLeftRound = testUpdateRound, testUpdateRound
	c.UpdateRoundWithdrawals = 1
	opened := c.LastReady
	c.UpdateOpenedAt = &opened
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatalf("record the round the worker left: %v", err)
	}
	machine = h.supervisor.restart(t, token)

	round := testUpdateRound + "/2"
	answer := claim.ReadyForUpdateRequest{
		ClaimToken: token, SessionID: session, Secret: registration.Secret, Generation: registration.Generation,
		Round: round, Head: "9f1c0a7d4b2e6f8a3c5d1e7b9a0f2c4d6e8b1a35",
	}
	wantRefusal(t, h.readyForUpdate(answer), http.StatusConflict,
		"ready_for_update refused: the answer comes from a process in another pod than the update round's own. "+
			"It answers \""+round+"\". The daemon started this claim in another pod than that round's own. "+
			"Do not answer \""+round+"\" again. The daemon asks this claim for no answer now")
	if after := machine.Claim(); after.UpdateRound != testUpdateRound || after.UpdateLeftRound != testUpdateRound ||
		after.UpdateSignalledAt != nil || after.UpdateHead != "" {
		t.Fatalf("the refusal changed the round or recorded the answer: %+v", after)
	}
}

func TestReadyForUpdateForAPluginRoundThisBootEndedIsRefusedAndRecordsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	registration := h.registered(boot, session)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("no machine for the implementer")
	}
	if err := machine.Handle(h.ctx, supervise.RequestReady{
		Claim: token, Generation: registration.Generation, Session: session,
	}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	round := supervise.PluginRoundPrefix + strconv.Itoa(DaemonAPIVersion())
	if err := machine.Handle(h.ctx, supervise.PodUpdateOpen{Claim: token, Round: round, Reasons: "plugin"}); err != nil {
		t.Fatalf("open the plugin round: %v", err)
	}
	if err := machine.Handle(h.ctx, supervise.PodUpdateEnded{Claim: token, Round: round}); err != nil {
		t.Fatalf("end the plugin round: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.UpdateRound != "" {
		t.Fatalf("the claim after the boot's end is in %q, want no round: the end takes it out of the round whole", c.UpdateRound)
	}
	state := machine.Claim().State

	answer := claim.ReadyForUpdateRequest{
		ClaimToken: token, SessionID: session, Secret: registration.Secret,
		Generation: registration.Generation, Round: round,
		Head: "9f1c0a7d4b2e6f8a3c5d1e7b9a0f2c4d6e8b1a35",
	}
	wantRefusal(t, h.readyForUpdate(answer), http.StatusConflict,
		"ready_for_update refused: the answer names an update round this claim is not in. "+
			"It answers \""+round+"\", and this claim is in no update round. "+
			"The daemon asks this claim for no answer now")

	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	c := machine.Claim()
	if c.UpdateRound != "" || c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("the claim after the refused answer = %+v, want nothing of the round or the answer recorded", c)
	}
	if c.State != state {
		t.Errorf("the claim after the refused answer is %s, want %s: a refused answer neither fails nor retires it",
			c.State, state)
	}
}
