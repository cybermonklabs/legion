package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newStaleHarness(t *testing.T) (*harness, *bytes.Buffer) {
	t.Helper()
	h := newHarness(t)
	logs := &bytes.Buffer{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		PromptAgents: testPromptAgents, PluginRelaunchable: true,
		State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log:            slog.New(slog.NewJSONHandler(logs, nil)),
		ProjectRelease: &fakeProjectRelease{},
	}).Handler
	return h, logs
}

func newNoInstallHarness(t *testing.T, noInstall func(supervise.Claim) bool) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		PromptAgents: testPromptAgents, PluginRelaunchable: true, NoPluginInstall: noInstall,
		State: fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}).Handler
	return h
}

func TestAClaimWhoseLaunchInstallsNoPluginIsServedOnItsOldContract(t *testing.T) {
	t.Parallel()
	claudeRole := claim.RoleImplementer
	h := newNoInstallHarness(t, func(c supervise.Claim) bool { return c.Role == claudeRole })
	stale := DaemonAPIVersion() - 1

	for _, tc := range []struct {
		role   claim.Role
		issue  string
		served bool
	}{
		{role: claudeRole, issue: "LEGION-208", served: true},
		{role: claim.RoleTester, issue: "LEGION-209"},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			token, boot := h.launch(tc.issue, tc.role)
			session := "ses_" + string(tc.role)
			current := h.registerContract(boot, session, DaemonAPIVersion(), true)
			h.makeStale(t, token, session, current.Secret, stale)
			if c := h.stored(token); c.UpdateRound != "" {
				t.Fatalf("%s is in round %q: this case proves nothing, since an open round serves a stale claim already", tc.role, c.UpdateRound)
			}

			ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
				ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
			}, nil)
			grants := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: session, Secret: current.Secret, Tree: tc.issue, Issue: tc.issue,
			}, nil)

			if !tc.served {
				if ready.Code != http.StatusNoContent {
					t.Fatalf("ready from the stale control claim = %d, want 204: a stale claim's ready is served; body %s", ready.Code, ready.Body)
				}
				outcome, _ := h.turnOutcome(claim.TurnOutcomeRequest{
					AgentCaller: claim.AgentCaller{ClaimToken: token, SessionID: session, Secret: current.Secret},
					Generation:  current.Generation, Sequence: 1, Outcome: claim.TurnClean,
				})
				wantRefusal(t, outcome, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
				refused(t, grants, http.StatusConflict, "STALE_PLUGIN_CONTRACT")
				return
			}
			if ready.Code != http.StatusNoContent {
				t.Fatalf("ready from a claim no install can carry = %d, want 204; body %s", ready.Code, ready.Body)
			}
			if grants.Code != http.StatusOK {
				t.Fatalf("grants for a claim no install can carry = %d, want 200; body %s", grants.Code, grants.Body)
			}
			var grant GrantResponse
			decodeInto(t, grants, &grant)
			if grant.GrantID == "" {
				t.Fatalf("the grant %+v carries no handle", grant)
			}
		})
	}
}

func TestStaleClaimIsServedOnReadyAndRefusedOnGrantsAndLogsAWarn(t *testing.T) {
	t.Parallel()
	h, logs := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registerContract(boot, session, DaemonAPIVersion(), true)
	stale := DaemonAPIVersion() - 1
	h.makeStale(t, token, session, current.Secret, stale)
	sentence := claim.StalePluginContract(stale, DaemonAPIVersion()).Message

	ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
	}, nil)
	if ready.Code != http.StatusNoContent {
		t.Errorf("ready from a stale claim = %d, want 204: its ready is served; body %s", ready.Code, ready.Body)
	}

	grantsRecorder := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: session, Secret: current.Secret, Tree: "LEGION-208", Issue: "LEGION-208",
	}, nil)
	refusedSaying(t, grantsRecorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", sentence)

	logged := logs.String()
	if !strings.Contains(logged, staleRefusalLine) {
		t.Fatalf("logs %s do not carry the refusal's Warn line", logged)
	}
	if !strings.Contains(logged, fmt.Sprintf(`"pluginContract":%d`, stale)) ||
		!strings.Contains(logged, fmt.Sprintf(`"daemonApiVersion":%d`, DaemonAPIVersion())) {
		t.Fatalf("logs %s do not name both contracts", logged)
	}
	for line := range strings.Lines(logged) {
		if strings.Contains(line, staleRefusalLine) &&
			strings.Contains(line, `"route":"/legion/v1/claims/ready"`) {
			t.Errorf("logs carry the stale refusal of the ready the daemon served: %s", line)
		}
	}
	if strings.Contains(logged, current.Secret) {
		t.Fatalf("logs %s carry the claim's secret", logged)
	}
}

func TestStaleClaimIsRefusedOnHandoffComplete(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	h, _ := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	grantID := implementer.grant(t)
	stale := DaemonAPIVersion() - 1
	endTurn(t, h, implementer.token)
	h.makeStale(t, implementer.token, implementer.session, implementer.secret, stale)

	recorder := h.complete(HandoffCompleteRequest{GrantID: grantID, Summary: "implemented", Commit: "aabbcc"})
	refusedSaying(t, recorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
}

func endTurn(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the turn of %s: %v", token, err)
	}
}

func TestStaleClaimInATurnIsServedWhileItsRelaunchIsHeld(t *testing.T) {
	t.Parallel()
	stale := DaemonAPIVersion() - 1
	for _, tc := range []struct {
		name   string
		inTurn bool
	}{
		{name: "in a turn", inTurn: true},
		{name: "out of its turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			h, _ := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			grantID := tester.grant(t)
			written := tester.report("test", 1)
			if !tc.inTurn {
				endTurn(t, h, tester.token)
			}
			h.makeStale(t, tester.token, tester.session, tester.secret, stale)
			c := h.stored(tester.token)
			if c.UpdateRound != "" {
				t.Fatalf("the claim is in round %q: this case proves nothing, since an open round serves a stale claim already", c.UpdateRound)
			}
			if working := c.State == supervise.StateWorking; working != tc.inTurn {
				t.Fatalf("the claim is %s, want working = %v", c.State, tc.inTurn)
			}

			ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
				ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret, Generation: c.Generation,
			}, nil)
			grants := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: tester.session, Secret: tester.secret, Tree: tester.tree, Issue: tester.issue,
			}, nil)
			completed := h.complete(HandoffCompleteRequest{
				GrantID: grantID, Summary: "tests pass", Verdict: "pass", Report: written,
			})

			if !tc.inTurn {
				if ready.Code != http.StatusNoContent {
					t.Fatalf("ready from the stale claim out of its turn = %d, want 204: a stale claim's ready is served; body %s", ready.Code, ready.Body)
				}
				outcome, _ := h.turnOutcome(claim.TurnOutcomeRequest{
					AgentCaller: claim.AgentCaller{ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret},
					Generation:  c.Generation, Sequence: 1, Outcome: claim.TurnClean,
				})
				wantRefusal(t, outcome, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
				refused(t, grants, http.StatusConflict, "STALE_PLUGIN_CONTRACT")
				refused(t, completed, http.StatusConflict, "STALE_PLUGIN_CONTRACT")
				return
			}
			if ready.Code != http.StatusNoContent {
				t.Fatalf("ready from a claim whose relaunch is held = %d, want 204; body %s", ready.Code, ready.Body)
			}
			if grants.Code != http.StatusOK {
				t.Fatalf("grants for a claim whose relaunch is held = %d, want 200; body %s", grants.Code, grants.Body)
			}
			var grant GrantResponse
			decodeInto(t, grants, &grant)
			if grant.GrantID == "" {
				t.Fatalf("the grant %+v carries no handle, so the turn has nothing to push with", grant)
			}
			if completed.Code != http.StatusOK {
				t.Fatalf("handoff/complete from a claim whose relaunch is held = %d, want 200; body %s", completed.Code, completed.Body)
			}
		})
	}
}

func TestUndecodableGrantsBodyRefusesAStaleClaimButNamesTheFieldForACurrentOne(t *testing.T) {
	t.Parallel()
	h, logs := newStaleHarness(t)
	body := func(session, secret string) string {
		return fmt.Sprintf(`{"sessionId":%q,"secret":%q,"tree":"LEGION-208","issue":"LEGION-208","push":true}`, session, secret)
	}

	staleToken, staleBoot := h.launch("LEGION-208", claim.RoleImplementer)
	staleSession := "ses_stale"
	staleCurrent := h.registerContract(staleBoot, staleSession, DaemonAPIVersion(), true)
	stale := DaemonAPIVersion() - 1
	h.makeStale(t, staleToken, staleSession, staleCurrent.Secret, stale)
	staleRecorder := h.request(http.MethodPost, "/legion/v1/grants", body(staleSession, staleCurrent.Secret), nil)
	refused(t, staleRecorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT")

	_, currentBoot := h.launch("LEGION-209", claim.RoleImplementer)
	currentSession := "ses_current"
	currentRegistered := h.registerContract(currentBoot, currentSession, DaemonAPIVersion(), true)
	currentBody := fmt.Sprintf(`{"sessionId":%q,"secret":%q,"tree":"LEGION-209","issue":"LEGION-209","push":true}`, currentSession, currentRegistered.Secret)
	currentRecorder := h.request(http.MethodPost, "/legion/v1/grants", currentBody, nil)
	if currentRecorder.Code != http.StatusBadRequest {
		t.Fatalf("a current claim's unknown-field body = %d, want 400; body %s", currentRecorder.Code, currentRecorder.Body)
	}
	if !strings.Contains(currentRecorder.Body.String(), "push") {
		t.Fatalf("400 body %s does not name the unknown field", currentRecorder.Body)
	}

	logged := logs.String()
	if !strings.Contains(logged, `"msg":"api: refused an undecodable request body"`) ||
		!strings.Contains(logged, `"route":"/legion/v1/grants"`) || !strings.Contains(logged, `push`) {
		t.Fatalf("logs %s do not name the route and the decoder's error for the undecodable body", logged)
	}
}

func TestUndecodableReadyBodyNamesTheFieldForAStaleClaimAndACurrentOne(t *testing.T) {
	t.Parallel()
	h, _ := newStaleHarness(t)
	withClaim := func(token claim.Token, session, secret string) string {
		return fmt.Sprintf(`{"claimToken":%q,"sessionId":%q,"secret":%q,"generation":1,"push":true}`, token, session, secret)
	}

	staleToken, staleBoot := h.launch("LEGION-208", claim.RoleImplementer)
	staleSession := "ses_stale_ready"
	staleCurrent := h.registerContract(staleBoot, staleSession, DaemonAPIVersion(), true)
	stale := DaemonAPIVersion() - 1
	h.makeStale(t, staleToken, staleSession, staleCurrent.Secret, stale)
	staleRecorder := h.request(http.MethodPost, "/legion/v1/claims/ready", withClaim(staleToken, staleSession, staleCurrent.Secret), nil)
	wantRefusal(t, staleRecorder, http.StatusBadRequest, `invalid request body: json: unknown field "push"`)

	currentToken, currentBoot := h.launch("LEGION-209", claim.RoleImplementer)
	currentSession := "ses_current_ready"
	currentRegistered := h.registerContract(currentBoot, currentSession, DaemonAPIVersion(), true)
	currentRecorder := h.request(http.MethodPost, "/legion/v1/claims/ready", withClaim(currentToken, currentSession, currentRegistered.Secret), nil)
	if currentRecorder.Code != http.StatusBadRequest {
		t.Fatalf("a current claim's unknown-field ready body = %d, want 400; body %s", currentRecorder.Code, currentRecorder.Body)
	}
	if !strings.Contains(currentRecorder.Body.String(), "push") {
		t.Fatalf("400 body %s does not name the unknown field", currentRecorder.Body)
	}
}

func TestUndecodableHandoffCompleteBodyRefusesAStaleClaimButNamesTheFieldForACurrentOne(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	h, _ := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	stale := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	staleGrant := stale.grant(t)
	endTurn(t, h, stale.token)
	h.makeStale(t, stale.token, stale.session, stale.secret, DaemonAPIVersion()-1)
	staleBody := fmt.Sprintf(`{"grantId":%q,"summary":"implemented","commit":"aabbcc","push":true}`, staleGrant)

	staleRecorder := h.request(http.MethodPost, "/legion/v1/handoff/complete", staleBody, nil)
	refused(t, staleRecorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT")

	seedIssueAt(t, h, "LEGION-209", phase.Implementing)
	current := newLiveClaim(t, h, "LEGION-209", claim.RoleImplementer)
	currentGrant := current.grant(t)
	currentBody := fmt.Sprintf(`{"grantId":%q,"summary":"implemented","commit":"aabbcc","push":true}`, currentGrant)

	currentRecorder := h.request(http.MethodPost, "/legion/v1/handoff/complete", currentBody, nil)
	if currentRecorder.Code != http.StatusBadRequest {
		t.Fatalf("a current claim's unknown-field handoff/complete body = %d, want 400; body %s", currentRecorder.Code, currentRecorder.Body)
	}
	if !strings.Contains(currentRecorder.Body.String(), "push") {
		t.Fatalf("400 body %s does not name the unknown field", currentRecorder.Body)
	}
}

func TestUndecodableRegisterBodyReachesRegistration(t *testing.T) {
	t.Parallel()
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	body := fmt.Sprintf(`{"bootToken":%q,"sessionId":"ses_architect","ompSessionFile":"/sessions/ses_architect.jsonl","agentId":"agent-ses_architect","pluginContract":23,"workerSecret":"x"}`, boot)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", body, nil)

	if recorder.Code != http.StatusOK {
		t.Fatalf("register with an unknown field = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if stored := h.stored(token); stored.PluginContract != 23 {
		t.Fatalf("stored pluginContract = %d, want 23 recorded despite the unknown field", stored.PluginContract)
	}
}

func TestAStaleRegistrationsRefusalIsFlushedWholeBeforeItsStop(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, boot := h.launch("LEGION-208", claim.RoleImplementer)
	stale := DaemonAPIVersion() - 1

	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: "ses_implementer", OmpSessionFile: "/sessions/ses_implementer.jsonl",
		AgentID: "agent-ses_implementer", PluginContract: stale,
	}, nil)

	wantRefusal(t, recorder, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
	if !recorder.Flushed {
		t.Fatal("the refusal was not flushed before the route returned")
	}
	if got, want := recorder.Result().Header.Get("Content-Length"), strconv.Itoa(recorder.Body.Len()); got != want {
		t.Fatalf("the refusal states Content-Length %q, want %s, its body's length", got, want)
	}
}

func TestStateRouteUntouchedForAStaleClaim(t *testing.T) {
	t.Parallel()
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	current := h.registerContract(boot, "ses_implementer", DaemonAPIVersion(), true)
	h.makeStale(t, token, "ses_implementer", current.Secret, DaemonAPIVersion()-1)
	if c := h.stored(token); c.PluginContract == DaemonAPIVersion() || !supervise.HoldsCapability(c.State) {
		t.Fatalf("%s is at contract %d in %s: this case proves nothing unless the claim is stale and holds its capability", token, c.PluginContract, c.State)
	}

	recorder := h.request(http.MethodGet, "/legion/v1/state", nil, readerHeader(current.Secret, token))
	if recorder.Code != http.StatusOK {
		t.Fatalf("state read with the stale claim's own secret and claim = %d, want 200; body %s", recorder.Code, recorder.Body)
	}

	if control := h.request(http.MethodGet, "/legion/v1/state", nil, readerHeader(current.Secret, "")); control.Code != http.StatusForbidden {
		t.Fatalf("control: state read with the stale claim's secret and no claim named = %d, want 403; body %s", control.Code, control.Body)
	}
}

func TestUnrelaunchableDaemonRefusesNoCallForAStaleClaim(t *testing.T) {
	t.Parallel()
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registerContract(boot, session, DaemonAPIVersion(), false)
	h.makeStale(t, token, session, current.Secret, DaemonAPIVersion()-1)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready from a stale claim on an unrelaunchable daemon = %d, want 204; body %s", recorder.Code, recorder.Body)
	}
	grants := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: session, Secret: current.Secret, Tree: "LEGION-208", Issue: "LEGION-208",
	}, nil)
	if grants.Code != http.StatusOK {
		t.Fatalf("grants for a stale claim on an unrelaunchable daemon = %d, want 200; body %s", grants.Code, grants.Body)
	}
	var grant GrantResponse
	decodeInto(t, grants, &grant)
	if grant.GrantID == "" {
		t.Fatalf("the grant %+v carries no handle", grant)
	}
}

func TestOperatorControllersStaleGrantIsRefused(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	capability := h.mintedSecret()
	registration := h.registeredController(capability, "ses_operator")
	stale := DaemonAPIVersion() - 1
	controllerRecord, found, err := h.store.Controller(context.Background(), testProject)
	if err != nil || !found {
		t.Fatalf("read the controller record: found=%v err=%v", found, err)
	}
	if ok, err := h.store.RegisterController(context.Background(), testProject, controllerRecord.Generation,
		"ses_operator", secretHash(registration.Secret), time.Now().UTC(), stale); err != nil || !ok {
		t.Fatalf("seed the controller's stale contract: ok=%v err=%v", ok, err)
	}

	recorder := h.controllerSessionGrant("ses_operator", registration.Secret)

	refusedSaying(t, recorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", claim.StaleControllerContract(stale, DaemonAPIVersion()).Message)
}

func TestOperatorBearerGrantRedeemsDespiteTheControllerRecordsStaleContract(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	capability := h.mintedSecret()
	registration := h.registeredController(capability, "ses_operator")
	stale := DaemonAPIVersion() - 1
	controllerRecord, found, err := h.store.Controller(context.Background(), testProject)
	if err != nil || !found {
		t.Fatalf("read the controller record: found=%v err=%v", found, err)
	}
	if ok, err := h.store.RegisterController(context.Background(), testProject, controllerRecord.Generation,
		"ses_operator", secretHash(registration.Secret), time.Now().UTC(), stale); err != nil || !ok {
		t.Fatalf("seed the controller's stale contract: ok=%v err=%v", ok, err)
	}

	grant := controllerGrant(t, h)

	recorder := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{
		GrantID: grant.GrantID, Issue: "LEGION-208", Status: "todo", ExpectedSequence: 7,
	}, nil)
	if recorder.Code == http.StatusConflict {
		t.Fatalf("operator-bearer grant redeem = 409, want no stale refusal; body %s", recorder.Body)
	}

	sessionRecorder := h.controllerSessionGrant("ses_operator", registration.Secret)
	refusedSaying(t, sessionRecorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", claim.StaleControllerContract(stale, DaemonAPIVersion()).Message)
}

func TestWrongSecretStillRefusedBeforeAnyStaleCheck(t *testing.T) {
	t.Parallel()
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registerContract(boot, "ses_implementer", DaemonAPIVersion()-1, true)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: "the wrong secret", Generation: 1,
	}, nil)

	wantRefusal(t, recorder, http.StatusForbidden, "Invalid session secret")
}
