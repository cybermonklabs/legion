package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (h *harness) registration(bootToken, session string, contract int) []byte {
	h.t.Helper()
	var header http.Header
	sent := DaemonAPIVersion()
	if contract != 0 {
		header = http.Header{pluginContractHeader: {strconv.Itoa(contract)}}
		sent = contract
	}
	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent-" + session, PluginContract: sent,
	}, header)
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("register %s = %d, want 200; body %s", session, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

func (h *harness) registeredRole(bootToken, session string, contract int) (claim.RegisterResponse, map[string]any) {
	h.t.Helper()
	body := h.registration(bootToken, session, contract)
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		h.t.Fatalf("decode the registration of %s: %v; body %s", session, err, body)
	}
	return registered, answerKeys(h.t, body)
}

func answerKeys(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var keys map[string]any
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	return keys
}

func wantReplaces(t *testing.T, what string, keys map[string]any, want string) {
	t.Helper()
	got, carried := keys["replaces"]
	switch {
	case want == "" && carried:
		t.Errorf("%s answered replaces %v, want no replaces key", what, got)
	case want != "" && got != want:
		t.Errorf("%s answered replaces %v (carried: %v), want %q", what, got, carried, want)
	}
}

func (h *harness) abandon(token claim.Token, session string) string {
	h.t.Helper()
	h.suspend(token)
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.RequestForgetSession{Claim: token, Session: session, By: supervise.SuspendedByOperator}); err != nil {
		h.t.Fatalf("forget %s's session %s: %v", token, session, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
		h.t.Fatalf("resume %s: %v", token, err)
	}
	if got := m.Claim().Abandoned.Session; got != session {
		h.t.Fatalf("%s abandoned %q, want %s", token, got, session)
	}
	return h.bootToken(token)
}

func TestARegistrationNamesTheSessionItsClaimAbandonedUntilAReleaseFreesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	owner, boot := h.launch("LEGION-901", claim.RoleImplementer)

	registered, keys := h.registeredRole(boot, "ses_first", 0)
	wantReplaces(t, "the first registration of a claim that abandoned no session", keys, "")
	h.readyAt(owner, "ses_first", registered)

	boot = h.abandon(owner, "ses_first")
	registered, keys = h.registeredRole(boot, "ses_second", 0)
	wantReplaces(t, "the registration of the new session", keys, "ses_first")
	if registered.Replaces != "ses_first" {
		t.Errorf("the registration of the new session decodes replaces %q, want ses_first", registered.Replaces)
	}
	h.readyAt(owner, "ses_second", registered)

	boot = h.relaunch(owner)
	registered, keys = h.registeredRole(boot, "ses_second", 0)
	wantReplaces(t, "the registration of a relaunch resuming the new session", keys, "ses_first")
	h.readyAt(owner, "ses_second", registered)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(owner)+"/release-names", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the release of %s's names = %d, want 200; body %s", owner, recorder.Code, recorder.Body)
	}
	var released ReleasedNames
	if err := json.Unmarshal(recorder.Body.Bytes(), &released); err != nil || released.Abandoned != "ses_first" {
		t.Fatalf("the release answered %s (%v), want ses_first released", recorder.Body, err)
	}

	other, otherBoot := h.launch("LEGION-902", claim.RoleTester)
	taken, keys := h.registeredRole(otherBoot, "ses_first", 0)
	if taken.ClaimToken != other {
		t.Fatalf("%s registering the released ses_first answered %+v, want it admitted", other, taken)
	}
	wantReplaces(t, "the registration of another claim that took the released session", keys, "")

	boot = h.relaunch(owner)
	_, keys = h.registeredRole(boot, "ses_second", 0)
	wantReplaces(t, "the registration of a relaunch after the release", keys, "")
}

func TestARegistrationOfTheAbandonedSessionItselfReplacesNone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	owner, boot := h.launch("LEGION-903", claim.RoleImplementer)
	registered, _ := h.registeredRole(boot, "ses_first", 0)
	h.readyAt(owner, "ses_first", registered)

	boot = h.abandon(owner, "ses_first")
	_, keys := h.registeredRole(boot, "ses_first", 0)
	wantReplaces(t, "the registration of the abandoned session itself", keys, "")
}

func TestAnOlderContractIsServedNoReplaces(t *testing.T) {
	t.Parallel()
	h := newHarnessUnrelaunchable(t)
	for _, tc := range []struct {
		issue, session string
		contract       int
		want           string
	}{
		{issue: "LEGION-904", session: "ses_older", contract: entryNumber(replacesContract) - 1},
		{issue: "LEGION-905", session: "ses_current", contract: entryNumber(replacesContract), want: "ses_current"},
	} {
		owner, boot := h.launch(tc.issue, claim.RoleImplementer)
		registered, _ := h.registeredRole(boot, tc.session, 0)
		h.readyAt(owner, tc.session, registered)
		boot = h.abandon(owner, tc.session)
		replacing, keys := h.registeredRole(boot, tc.session+"_next", tc.contract)
		wantReplaces(t, "the registration of a caller stating contract "+strconv.Itoa(tc.contract), keys, tc.want)
		if replacing.ClaimToken != owner {
			t.Errorf("the registration stating contract %d answered %+v, want %s", tc.contract, replacing, owner)
		}
	}
}

func TestOnlyARegistrationThatCarriesAMovedKeyIsPlacedByItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id     AnswerID
		body   any
		placed bool
	}{
		{AnswerRegister, claim.RegisterResponse{}, false},
		{AnswerRegister, claim.RegisterResponse{Replaces: "ses_first"}, true},
		{AnswerRegisterController, ControllerRegisterResponse{}, false},
		{AnswerRegisterController, ControllerRegisterResponse{Replaces: "ses_first"}, true},
		{AnswerRegisterController, ControllerRegisterResponse{WatchedWorkflows: describedWatchedWorkflows}, true},
		{AnswerRegisterController, ControllerRegisterResponse{RepositorySkills: goldenRepositorySkills}, true},
	} {
		if got := placedByPod(tc.id, tc.body); got != tc.placed {
			t.Errorf("placedByPod(%s, %+v) = %v, want %v", tc.id, tc.body, got, tc.placed)
		}
	}
}

func TestALaunchedControllersRegistrationNamesTheSessionItsClaimAbandoned(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, true)
	token, boot := h.launchController()
	wantReplaces(t, "the launched controller's first registration", answerKeys(t, h.registration(boot, "ses_first", 0)), "")

	boot = h.abandon(token, "ses_first")
	body := h.registration(boot, "ses_second", 0)
	wantReplaces(t, "the launched controller's registration of its new session", answerKeys(t, body), "ses_first")
	var registered ControllerRegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil || registered.ClaimToken != token || registered.Replaces != "ses_first" {
		t.Errorf("the launched controller's registration answered %s (%v), want %s replacing ses_first", body, err, token)
	}
}

func TestTheOperatorsControllerIsAnsweredNoReplaces(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	for _, session := range []string{"ses_operator_first", "ses_operator_second"} {
		recorder := h.register(h.mintedSecret(), session)
		if recorder.Code != http.StatusOK {
			t.Fatalf("register %s with the controller capability = %d, want 200; body %s", session, recorder.Code, recorder.Body)
		}
		wantReplaces(t, "the operator's controller's registration of "+session, answerKeys(t, recorder.Body.Bytes()), "")
	}
}

func TestReplacedSessionLeavesAnotherAgentsSessionUnhanded(t *testing.T) {
	t.Parallel()
	const left = "ses_before"
	for _, tc := range []struct {
		name         string
		sessionAgent plan.AgentID
		abandoned    plan.AgentID
		want         string
	}{
		{name: "the claim's own agent's session", sessionAgent: "key:b", abandoned: "key:b", want: left},
		{name: "a session another agent held", sessionAgent: "key:b", abandoned: "step:1:a", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := supervise.Claim{
				SessionAgent: tc.sessionAgent,
				Abandoned:    supervise.AbandonedSession{Session: left, Agent: tc.abandoned},
			}
			if got := replacedSession(c, "ses_now"); got != tc.want {
				t.Fatalf("replacedSession of a claim whose abandoned session is %s's and whose agent is %s = %q, want %q",
					tc.abandoned, tc.sessionAgent, got, tc.want)
			}
		})
	}
}
