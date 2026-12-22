package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// newStaleHarness is a harness with its log captured so a test can read the Warn line a
// stale-caller or an undecodable-body refusal writes (LEGION-164). Its supervise deps can
// relaunch a stale-plugin process (newHarness's default).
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
		Log: slog.New(slog.NewJSONHandler(logs, nil)),
	}).Handler
	return h, logs
}

// newNoInstallHarness is a harness whose daemon knows which claims a launch installs no plugin
// for (Options.NoPluginInstall, the daemon's noPluginInstall over the harness of each claim's
// role, which the plan of its issue decides for a role the plan defines), relaunchable like
// newStaleHarness's so the rest of the stale-caller rule still applies.
func newNoInstallHarness(t *testing.T, noInstall func(context.Context, supervise.Claim) (bool, error)) *harness {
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

// newCheckerHarnessInstallingNothing is newNoInstallHarness under a deployment that defines the
// checker (checkerDeployment, newHarnessIn), on a daemon that can relaunch a stale-plugin process
// or relaunches onto no plugin (relaunchable, wired onto supervise.Deps and Options alike), whose
// daemon knows which claims a launch installs no plugin for (Options.NoPluginInstall).
func newCheckerHarnessInstallingNothing(t *testing.T, relaunchable bool, noInstall func(context.Context, supervise.Claim) (bool, error)) *harness {
	t.Helper()
	h := newHarnessIn(t, relaunchable, checkerDeployment())
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		PromptAgents: testPromptAgents, PluginRelaunchable: relaunchable, NoPluginInstall: noInstall,
		Deployment: checkerDeployment(),
		State:      fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}).Handler
	return h
}

// A claim on an older plugin is served on its old contract whether or not its launch installs a
// plugin, and so is a replacement launch whose plugin registered below its work's minimum (R43):
// the work's delivery, not the claim's calls, decides a restart.
func TestAClaimWhoseLaunchInstallsNoPluginIsServedOnItsOldContract(t *testing.T) {
	claudeRole := claim.RoleImplementer
	h := newNoInstallHarness(t, func(_ context.Context, c supervise.Claim) (bool, error) { return c.Role == claudeRole, nil })
	stale := DaemonAPIVersion() - 1

	for _, tc := range []struct {
		role        claim.Role
		issue       string
		replacement bool
	}{
		{role: claudeRole, issue: "LEGION-208"},
		{role: claim.RoleTester, issue: "LEGION-209", replacement: true},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			token, boot := h.launch(tc.issue, tc.role)
			session := "ses_" + string(tc.role)
			current := h.registered(boot, session)
			if tc.replacement {
				h.makeStaleReplacement(t, token, session, current.Secret, stale)
			} else {
				h.makeStale(t, token, session, current.Secret, stale)
			}
			if c := h.stored(token); c.UpdateRound != "" {
				t.Fatalf("%s is in round %q: this case proves nothing, since an open round serves a stale claim already", tc.role, c.UpdateRound)
			}

			ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
				ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
			}, nil)
			grants := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: session, Secret: current.Secret, Tree: tc.issue, Issue: tc.issue,
			}, nil)

			if ready.Code != http.StatusNoContent {
				t.Fatalf("ready from a claim on contract %d = %d, want 204; body %s", stale, ready.Code, ready.Body)
			}
			if grants.Code != http.StatusOK {
				t.Fatalf("grants for a claim on contract %d = %d, want 200; body %s", stale, grants.Code, grants.Body)
			}
			var grant GrantResponse
			decodeInto(t, grants, &grant)
			if grant.GrantID == "" {
				t.Fatalf("the grant %+v carries no handle", grant)
			}
		})
	}
}

// A replacement launch whose plugin registered below its work's minimum is served on ready and
// grants as any claim is (R43), and no refusal of a call from another plugin contract is logged.
// Its work's delivery, not its calls, decides a restart.
func TestAReplacementBelowItsFloorIsServedOnReadyAndGrants(t *testing.T) {
	h, logs := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registered(boot, session)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, token, session, current.Secret, stale)

	ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
	}, nil)
	if ready.Code != http.StatusNoContent {
		t.Fatalf("ready from a replacement on contract %d below its floor %d = %d, want 204; body %s",
			stale, DaemonAPIVersion(), ready.Code, ready.Body)
	}
	grants := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: session, Secret: current.Secret, Tree: "LEGION-208", Issue: "LEGION-208",
	}, nil)
	if grants.Code != http.StatusOK {
		t.Fatalf("grants for a replacement on contract %d below its floor = %d, want 200; body %s", stale, grants.Code, grants.Body)
	}
	var grant GrantResponse
	decodeInto(t, grants, &grant)
	if grant.GrantID == "" {
		t.Fatalf("the grant %+v carries no handle", grant)
	}

	logged := logs.String()
	if strings.Contains(logged, `"msg":"api: refused a call from a process on another plugin contract"`) {
		t.Fatalf("logs %s carry a refusal of the replacement's calls", logged)
	}
	if strings.Contains(logged, current.Secret) {
		t.Fatalf("logs %s carry the claim's secret", logged)
	}
}

// newRegisteredClaim is role's claim of issue whose agent has registered on this daemon's
// contract and has not said it is ready.
func newRegisteredClaim(t *testing.T, h *harness, issue string, role claim.Role) liveClaim {
	t.Helper()
	token, boot := h.launch(issue, role)
	session := "ses_" + string(role) + "_" + issue
	registration := h.registered(boot, session)
	return liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
}

// endTurn ends the turn of token's worker, through the stream event the agent's turn ending posts
// (supervise.StreamTurnEnd), leaving the claim idle: a claim no held relaunch covers.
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

// A stale claim in no update round is served on ready, on grants and on handoff/complete (R43),
// whether its worker is in a turn or it is a replacement launch that registered below its work's
// minimum and has not said it is ready. In a turn, grants are what mint the GitHub App token the
// turn pushes and hands off with. Before its ready, each call is answered as the same call from a
// current claim registered on another issue is: the registered row's completion is compared with
// that twin's, so the case reads the plugin contract's part in the answer and nothing of the
// workflow's judgement of a completion from a claim given no task.
func TestAStaleClaimIsServedInATurnAndBeforeItsReady(t *testing.T) {
	stale := DaemonAPIVersion() - 1
	for _, tc := range []struct {
		name  string
		claim func(*testing.T, *harness, string) liveClaim
		state supervise.ClaimState
	}{
		// newLiveClaim delivers the run's task and starts its turn through the machine.
		{name: "in a turn", state: supervise.StateWorking, claim: func(t *testing.T, h *harness, issue string) liveClaim {
			return newLiveClaim(t, h, issue, claim.RoleTester)
		}},
		{name: "registered and not yet ready", state: supervise.StateRegistered, claim: func(t *testing.T, h *harness, issue string) liveClaim {
			return newRegisteredClaim(t, h, issue, claim.RoleTester)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			h, _ := newHandoffHarness(t, github, nil, nil)
			calls := func(tester liveClaim, grantID, written string) (ready, grants, completed *httptest.ResponseRecorder) {
				t.Helper()
				ready = h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
					ClaimToken: tester.token, SessionID: tester.session, Secret: tester.secret, Generation: h.stored(tester.token).Generation,
				}, nil)
				grants = h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
					SessionID: tester.session, Secret: tester.secret, Tree: tester.tree, Issue: tester.issue,
				}, nil)
				completed = h.complete(HandoffCompleteRequest{
					GrantID: grantID, Summary: "tests pass", Verdict: "pass", Report: written,
				})
				return ready, grants, completed
			}
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			tester := tc.claim(t, h, "LEGION-208")
			grantID := tester.grant(t)
			written := tester.report("test", 1)
			h.makeStaleReplacement(t, tester.token, tester.session, tester.secret, stale)
			c := h.stored(tester.token)
			if c.UpdateRound != "" {
				t.Fatalf("the claim is in round %q: this case proves nothing, since an open round serves a stale claim already", c.UpdateRound)
			}
			if c.State != tc.state || c.PluginContract != stale {
				t.Fatalf("the claim is %s at contract %d, want %s at %d", c.State, c.PluginContract, tc.state, stale)
			}

			ready, grants, completed := calls(tester, grantID, written)

			if ready.Code != http.StatusNoContent {
				t.Fatalf("ready from a stale claim %s = %d, want 204; body %s", tc.name, ready.Code, ready.Body)
			}
			if grants.Code != http.StatusOK {
				t.Fatalf("grants for a stale claim %s = %d, want 200; body %s", tc.name, grants.Code, grants.Body)
			}
			var grant GrantResponse
			decodeInto(t, grants, &grant)
			if grant.GrantID == "" {
				t.Fatalf("the grant %+v carries no handle, so the claim has nothing to push with", grant)
			}
			if tc.state == supervise.StateWorking {
				if completed.Code != http.StatusOK {
					t.Fatalf("handoff/complete from a stale claim in a turn = %d, want 200; body %s", completed.Code, completed.Body)
				}
				return
			}
			seedIssueAt(t, h, "LEGION-209", phase.Testing)
			twin := tc.claim(t, h, "LEGION-209")
			_, _, twinCompleted := calls(twin, twin.grant(t), twin.report("test", 1))
			if completed.Code != twinCompleted.Code || failureCodeOf(t, completed) != failureCodeOf(t, twinCompleted) {
				t.Fatalf("handoff/complete from the stale replacement = %d %s, want the answer of the current twin, %d %s",
					completed.Code, completed.Body, twinCompleted.Code, twinCompleted.Body)
			}
		})
	}
}

// failureCodeOf is the code of a refusal's Failure body, "" for an answer that carries none.
func failureCodeOf(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer.Body.Bytes(), &body)
	return body.Code
}

// A launch whose work names a minimum plugin contract is answered 200 when its plugin registers
// below that minimum (R43): the claim keeps its process, its launch generation and the contract
// the registration declared, nothing is failed, and no process is stopped or launched. The agent
// can say it is ready, and the same process registering again starts no launch either. The work's
// delivery decides a restart (supervise's gatePluginTask).
func TestAMarkedLaunchAcceptsRegistrationBelowItsFloor(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.requireLaunchFloor(t, token, DaemonAPIVersion())
	launched := h.stored(token)
	if launched.Locator == nil {
		t.Fatalf("the launch of %s records no process: this case proves nothing", token)
	}
	old := DaemonAPIVersion() - 1
	register := claim.RegisterRequest{
		BootToken: boot, SessionID: "ses_stale_launch", OmpSessionFile: "/sessions/stale-launch.jsonl",
		AgentID: "agent-stale-launch", PluginContract: old,
	}

	answer := h.request(http.MethodPost, "/legion/v1/claims/register", register, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("the registration on contract %d below the launch's floor %d = %d, want 200; body %s",
			old, DaemonAPIVersion(), answer.Code, answer.Body)
	}
	// The locator is compared by the process it names: two reads of the store give two copies of
	// its runtime-specific parts behind pointers.
	kept := h.stored(token)
	if kept.State != supervise.StateRegistered || kept.Generation != launched.Generation || kept.PluginContract != old ||
		kept.Session != "ses_stale_launch" || kept.Locator == nil || kept.Locator.Claim != launched.Locator.Claim ||
		kept.Locator.Incarnation != launched.Locator.Incarnation || kept.FailureCause != "" {
		t.Fatalf("the claim after the registration = %+v, want it registered on contract %d at generation %d on the process %+v, failed by nothing",
			kept, old, launched.Generation, *launched.Locator)
	}
	again := h.request(http.MethodPost, "/legion/v1/claims/register", register, nil)
	if again.Code != http.StatusOK {
		t.Fatalf("the same process registering again = %d, want 200; body %s", again.Code, again.Body)
	}
	var registered claim.RegisterResponse
	decodeInto(t, again, &registered)
	if ready := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_stale_launch", Secret: registered.Secret, Generation: launched.Generation,
	}, nil); ready.Code != http.StatusNoContent {
		t.Fatalf("ready after the registration below the floor = %d, want 204; body %s", ready.Code, ready.Body)
	}

	if n := launchesOf(h); n != 1 {
		t.Fatalf("the runtime was asked for %d launches of %s, want the one launch that registered", n, token)
	}
	if stops := len(h.runtime.CallsOf("Suspend")) + len(h.runtime.CallsOf("Release")); stops != 0 {
		t.Fatalf("the runtime was asked to stop %d processes, want none: the process that registered keeps running", stops)
	}
	if c := h.stored(token); c.State != supervise.StateReady || c.Generation != launched.Generation || c.PluginContract != old || c.FailureCause != "" {
		t.Fatalf("the claim after its ready = %+v, want it ready on contract %d at generation %d", c, old, launched.Generation)
	}
}

// idleStale is a worker as a boot on a new contract finds it between two tasks: registered on
// this daemon's contract, handed a task whose turn has ended, and then recorded at the contract
// before this daemon's (harness.makeStale). Its grant was minted while it was current.
type idleStale struct {
	liveClaim
	contract    int
	generation  uint64
	incarnation string
	launches    int
	grant       string
}

func newIdleStale(t *testing.T, h *harness, issue string, role claim.Role) idleStale {
	t.Helper()
	seedIssueAt(t, h, issue, phase.Testing)
	c := newLiveClaim(t, h, issue, role)
	grant := c.grant(t)
	endTurn(t, h, c.token)
	contract := DaemonAPIVersion() - 1
	h.makeStale(t, c.token, c.session, c.secret, contract)
	stored := h.stored(c.token)
	if stored.State != supervise.StateIdle || stored.UpdateRound != "" || stored.PluginContract != contract || stored.Locator == nil {
		t.Fatalf("the claim is %s in round %q at contract %d on %+v, want idle on a process in no round at %d: this case proves nothing",
			stored.State, stored.UpdateRound, stored.PluginContract, stored.Locator, contract)
	}
	return idleStale{liveClaim: c, contract: contract, generation: stored.Generation, incarnation: stored.Locator.Incarnation,
		launches: launchesOf(h), grant: grant}
}

// An idle claim on an older plugin contract is relaunched by nothing until the daemon's next task
// to it, so each call its process makes in the meantime is served as a current claim's is, on
// every route that refuses a stale caller while its relaunch is under way. Refused, it would fail
// its phase reminder, hold its pod from the idle release, and leave the silence sweep to task
// every idle stale worker again. ready_for_update from a claim in no round is refused as a
// current claim's is, by the round it names (supervise.ErrForeignUpdateRound), and an undecodable
// body gets the 400 naming its field that a current claim's gets.
//
// The same process can register again, once or twice, on its older contract (R43): it keeps its
// session, its process and its generation, and no launch is raised for it. A launch's registration
// below its work's minimum is accepted too (TestAMarkedLaunchAcceptsRegistrationBelowItsFloor).
func TestAnIdleStaleSessionsCallsAndRegistrationRetryAreServed(t *testing.T) {
	handoffHarness := func(t *testing.T) *harness {
		h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		return h
	}
	noContent := func(t *testing.T, _ *harness, _ idleStale, answer *httptest.ResponseRecorder) {
		t.Helper()
		if answer.Code != http.StatusNoContent {
			t.Fatalf("= %d, want 204; body %s", answer.Code, answer.Body)
		}
	}
	ok := func(into any) func(*testing.T, *harness, idleStale, *httptest.ResponseRecorder) {
		return func(t *testing.T, _ *harness, _ idleStale, answer *httptest.ResponseRecorder) {
			t.Helper()
			if answer.Code != http.StatusOK {
				t.Fatalf("= %d, want 200; body %s", answer.Code, answer.Body)
			}
			decodeInto(t, answer, into)
		}
	}
	for _, row := range []struct {
		name    string
		harness func(*testing.T) *harness
		call    func(*testing.T, *harness, idleStale) *httptest.ResponseRecorder
		want    func(*testing.T, *harness, idleStale, *httptest.ResponseRecorder)
	}{
		{name: "POST /claims/ready", want: noContent, call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
				ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation,
			}, nil)
		}},
		{name: "POST /claims/exit", want: noContent, call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
				ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation, Reason: "the phase is done",
			}, nil)
		}},
		{name: "POST /claims/turn-outcome", want: ok(&claim.TurnOutcomeResponse{}), call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/turn-outcome", claim.TurnOutcomeRequest{
				AgentCaller: claim.AgentCaller{ClaimToken: c.token, SessionID: c.session, Secret: c.secret},
				Generation:  c.generation, Sequence: 1, Outcome: claim.TurnClean,
			}, nil)
		}},
		{name: "POST /claims/activity", want: noContent, call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
				ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Activity: claim.SessionActivity{At: time.Now().UTC()},
			}, nil)
		}},
		{name: "POST /claims/release-records", want: ok(&ReleaseRecordsResponse{}), call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, releaseRecordsRoute, readRecords(c.token, c.secret, "2026-11-01T00:00:00Z"), nil)
		}},
		{name: "POST /claims/owed", want: ok(&OwedResponse{}), call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/owed", OwedRequest{ClaimToken: c.token, SessionID: c.session, Secret: c.secret}, nil)
		}},
		{name: "POST /claims/ready-for-update from a claim in no round",
			call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
				return h.readyForUpdate(claim.ReadyForUpdateRequest{
					ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation, Round: testUpdateRound,
				})
			},
			want: func(t *testing.T, _ *harness, _ idleStale, answer *httptest.ResponseRecorder) {
				t.Helper()
				if got := refusalSentence(t, answer, http.StatusConflict); !strings.Contains(got, supervise.ErrForeignUpdateRound.Error()) {
					t.Fatalf("the refusal says %q, want the refusal of the round it names (%q)", got, supervise.ErrForeignUpdateRound)
				}
			}},
		{name: "POST /claims/ready-for-update with an unknown field",
			call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
				return h.request(http.MethodPost, "/legion/v1/claims/ready-for-update", fmt.Sprintf(
					`{"claimToken":%q,"sessionId":%q,"secret":%q,"generation":%d,"round":%q,"push":true}`,
					c.token, c.session, c.secret, c.generation, testUpdateRound), nil)
			},
			want: func(t *testing.T, _ *harness, _ idleStale, answer *httptest.ResponseRecorder) {
				t.Helper()
				if got := refusalSentence(t, answer, http.StatusBadRequest); !strings.Contains(got, "push") {
					t.Fatalf("the refusal says %q, want the decoder's error naming the unknown field", got)
				}
			}},
		{name: "POST /grants, the claim form", want: ok(&GrantResponse{}), call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.tree, Issue: c.issue}, nil)
		}},
		{name: "POST /handoff/complete, a grant it redeems", harness: handoffHarness, want: ok(&HandoffCompleteResponse{}),
			call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
				return h.complete(HandoffCompleteRequest{
					GrantID: c.grant, Summary: "tests pass", Verdict: "pass", Report: c.report("test", 1),
				})
			}},
		{name: "POST /claims/register on its older contract",
			call: func(_ *testing.T, h *harness, c idleStale) *httptest.ResponseRecorder {
				return h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
					BootToken: h.bootToken(c.token), SessionID: c.session, OmpSessionFile: "/sessions/" + c.session + ".jsonl",
					AgentID: "agent-" + c.session, PluginContract: c.contract,
				}, nil)
			},
			want: func(t *testing.T, h *harness, c idleStale, answer *httptest.ResponseRecorder) {
				t.Helper()
				if answer.Code != http.StatusOK {
					t.Fatalf("registration retry = %d %s, want 200 from the adopted process", answer.Code, answer.Body)
				}
				again := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
					BootToken: h.bootToken(c.token), SessionID: c.session, OmpSessionFile: "/sessions/" + c.session + ".jsonl",
					AgentID: "agent-" + c.session, PluginContract: c.contract,
				}, nil)
				if again.Code != http.StatusOK {
					t.Fatalf("a second registration retry = %d %s, want 200 from the adopted process", again.Code, again.Body)
				}
				adopted := h.stored(c.token)
				if adopted.State != supervise.StateIdle || adopted.Generation != c.generation || adopted.PluginContract != c.contract ||
					adopted.Session != c.session || adopted.Locator == nil || adopted.Locator.Incarnation != c.incarnation {
					t.Fatalf("registration retries moved the adopted process: %+v, want session %s on incarnation %s at generation %d",
						adopted, c.session, c.incarnation, c.generation)
				}
				if n := launchesOf(h); n != c.launches {
					t.Fatalf("the runtime was asked for %d launches of %s after the retries, want the %d before them", n, c.token, c.launches)
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			build := row.harness
			if build == nil {
				build = newHarness
			}
			h := build(t)
			c := newIdleStale(t, h, "LEGION-208", claim.RoleTester)
			row.want(t, h, c, row.call(t, h, c))
		})
	}
}

// refusalSentence is the sentence of a refusal answered with status, in either shape a route
// refuses with: a claim route's {"error": …} or a Failure that adds a code.
func refusalSentence(t *testing.T, answer *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if answer.Code != status {
		t.Fatalf("= %d, want %d; body %s", answer.Code, status, answer.Body)
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil || body.Error == "" {
		t.Fatalf("the refusal %s carries no sentence: %v", answer.Body, err)
	}
	return body.Error
}

// An undecodable grants body (an unknown field, as 2026-10-12's "push" was) gets the 400 naming
// the field, logged with the route and the decoder's error, from a replacement whose plugin
// registered below its work's minimum as from a current claim (R43): no plugin contract turns it
// into another answer.
func TestAnUndecodableGrantsBodyNamesTheFieldForAStaleClaimAsForACurrentOne(t *testing.T) {
	h, logs := newStaleHarness(t)
	body := func(session, secret string) string {
		return fmt.Sprintf(`{"sessionId":%q,"secret":%q,"tree":"LEGION-208","issue":"LEGION-208","push":true}`, session, secret)
	}

	staleToken, staleBoot := h.launch("LEGION-208", claim.RoleImplementer)
	staleSession := "ses_stale"
	staleCurrent := h.registered(staleBoot, staleSession)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, staleToken, staleSession, staleCurrent.Secret, stale)
	staleRecorder := h.request(http.MethodPost, "/legion/v1/grants", body(staleSession, staleCurrent.Secret), nil)
	if staleRecorder.Code != http.StatusBadRequest || !strings.Contains(staleRecorder.Body.String(), "push") {
		t.Fatalf("a stale claim's unknown-field grants body = %d %s, want 400 naming the field", staleRecorder.Code, staleRecorder.Body)
	}

	_, currentBoot := h.launch("LEGION-209", claim.RoleImplementer)
	currentSession := "ses_current"
	currentRegistered := h.registered(currentBoot, currentSession)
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

// An undecodable claims/ready body (an unknown field) gets the 400 naming the field from a
// replacement whose plugin registered below its work's minimum as from a current claim (R43), in
// the claim-route shape ({"error": …}), exactly as the grants family's own undecodable body does.
func TestAnUndecodableReadyBodyNamesTheFieldForAStaleClaimAsForACurrentOne(t *testing.T) {
	h, _ := newStaleHarness(t)
	withClaim := func(token claim.Token, session, secret string) string {
		return fmt.Sprintf(`{"claimToken":%q,"sessionId":%q,"secret":%q,"generation":1,"push":true}`, token, session, secret)
	}

	staleToken, staleBoot := h.launch("LEGION-208", claim.RoleImplementer)
	staleSession := "ses_stale_ready"
	staleCurrent := h.registered(staleBoot, staleSession)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, staleToken, staleSession, staleCurrent.Secret, stale)
	staleRecorder := h.request(http.MethodPost, "/legion/v1/claims/ready", withClaim(staleToken, staleSession, staleCurrent.Secret), nil)
	if got := refusalSentence(t, staleRecorder, http.StatusBadRequest); !strings.Contains(got, "push") {
		t.Fatalf("a stale claim's unknown-field ready body is refused %q, want the decoder's error naming the field", got)
	}

	currentToken, currentBoot := h.launch("LEGION-209", claim.RoleImplementer)
	currentSession := "ses_current_ready"
	currentRegistered := h.registered(currentBoot, currentSession)
	currentRecorder := h.request(http.MethodPost, "/legion/v1/claims/ready", withClaim(currentToken, currentSession, currentRegistered.Secret), nil)
	if currentRecorder.Code != http.StatusBadRequest {
		t.Fatalf("a current claim's unknown-field ready body = %d, want 400; body %s", currentRecorder.Code, currentRecorder.Body)
	}
	if !strings.Contains(currentRecorder.Body.String(), "push") {
		t.Fatalf("400 body %s does not name the unknown field", currentRecorder.Body)
	}
}

// An undecodable handoff/complete body (an unknown field), naming a grant minted while the claim
// was current, gets the 400 naming the field from a replacement whose plugin registered below its
// work's minimum as from a current claim's grant (R43): no plugin contract turns it into another
// answer, on this or any other grant-bearing route.
func TestAnUndecodableHandoffCompleteBodyNamesTheFieldForAStaleClaimAsForACurrentOne(t *testing.T) {
	github := newHandoffGitHub(t)
	h, _ := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	stale := newRegisteredClaim(t, h, "LEGION-208", claim.RoleImplementer)
	staleGrant := stale.grant(t)
	h.makeStaleReplacement(t, stale.token, stale.session, stale.secret, DaemonAPIVersion()-1)
	staleBody := fmt.Sprintf(`{"grantId":%q,"summary":"implemented","commit":"aabbcc","push":true}`, staleGrant)

	staleRecorder := h.request(http.MethodPost, "/legion/v1/handoff/complete", staleBody, nil)
	if staleRecorder.Code != http.StatusBadRequest || !strings.Contains(staleRecorder.Body.String(), "push") {
		t.Fatalf("a stale claim's unknown-field handoff/complete body = %d %s, want 400 naming the field", staleRecorder.Code, staleRecorder.Body)
	}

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

// A handoff/complete body whose summary holds a NUL character is an undecodable body like any
// other: from a replacement whose plugin registered below its work's minimum, as from a current
// claim, it gets the decoder's 400 naming the string's place (R43).
func TestANulHandoffCompleteBodyNamesTheStringForAStaleClaimAsForACurrentOne(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	stale := newRegisteredClaim(t, h, "LEGION-208", claim.RoleImplementer)
	staleGrant := stale.grant(t)
	h.makeStaleReplacement(t, stale.token, stale.session, stale.secret, DaemonAPIVersion()-1)
	wantRefusal(t, h.complete(HandoffCompleteRequest{GrantID: staleGrant, Summary: "implemented" + nulText, Commit: "aabbcc"}),
		http.StatusBadRequest, "invalid request body: "+nulError("summary", 13))

	seedIssueAt(t, h, "LEGION-209", phase.Implementing)
	current := newLiveClaim(t, h, "LEGION-209", claim.RoleImplementer)
	wantRefusal(t, h.complete(HandoffCompleteRequest{GrantID: current.grant(t), Summary: "implemented" + nulText, Commit: "aabbcc"}),
		http.StatusBadRequest, "invalid request body: "+nulError("summary", 13))
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the two refusals = %#v, want none applied", got)
	}
}

// The register route decodes leniently from the start: its body carries the contract the
// record-and-relaunch path needs, so an unknown field reaches registration rather than a 400.
func TestUndecodableRegisterBodyReachesRegistration(t *testing.T) {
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

// GET /legion/v1/state refuses no reader on account of a stale claim: the state route admits its
// readers by their credential alone (stateReader). The reader here is a replacement whose plugin
// registered below its work's minimum (makeStaleReplacement: recorded at the contract below the
// daemon's, live and holding its capability), presenting the secret its registration issued with
// its claim in Legion-Claim, as a plugin of contract entry 20261130025255 or later sends it. The
// control is the same secret with no claim named, which the route refuses: the read is admitted
// for the claim's credential, not for any bearer.
func TestStateRouteUntouchedForAStaleClaim(t *testing.T) {
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	current := h.registered(boot, "ses_implementer")
	h.makeStaleReplacement(t, token, "ses_implementer", current.Secret, DaemonAPIVersion()-1)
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

// A daemon without an installer serves a registered older plugin that has no
// launch floor. Its ready does not need plugin installation.
func TestUnrelaunchableDaemonRefusesNoCallForAStaleClaim(t *testing.T) {
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registered(boot, session)
	h.makeStale(t, token, session, current.Secret, DaemonAPIVersion()-1)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready from a stale claim on an unrelaunchable daemon = %d, want 204; body %s", recorder.Code, recorder.Body)
	}
}

// The operator's controller becomes stale only across a daemon restart (it cannot itself start on
// the wrong contract): a grant after the restart is refused 409 naming `legion controller start`,
// since the daemon is not the operator's controller's to relaunch.
func TestOperatorControllersStaleGrantIsRefused(t *testing.T) {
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

// An operator-bearer grant (the Controller: true grant `legion issue status` redeems on
// POST /legion/v1/issues/status with --operator-token-file) is returned by redeem without
// consulting the controller record at all (LEGION-164): a mint for it checks nothing about the
// record either (MintOperatorController, the grant route's operator form), so its own staleness is
// never the record's to answer for — only the controller session's own grant mint is
// (controllerSessionGrant). The record's stale contract that refuses the session's own mint
// (TestOperatorControllersStaleGrantIsRefused) leaves the operator-bearer grant's redeem
// untouched.
func TestOperatorBearerGrantRedeemsDespiteTheControllerRecordsStaleContract(t *testing.T) {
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

// A wrong secret is refused 403 whatever contract the claim records, and the right one is served
// on the same replacement whose plugin registered below its work's minimum (R43): authentication,
// not the plugin contract, decides the answer.
func TestAWrongSecretIsRefusedForAReplacementBelowItsFloor(t *testing.T) {
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	current := h.registered(boot, "ses_implementer")
	old := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, token, "ses_implementer", current.Secret, old)

	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: "the wrong secret", Generation: current.Generation,
	}, nil), http.StatusForbidden, "Invalid session secret")

	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: current.Secret, Generation: current.Generation,
	}, nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("ready with the right secret from a replacement on contract %d = %d, want 204; body %s", old, recorder.Code, recorder.Body)
	}
}
