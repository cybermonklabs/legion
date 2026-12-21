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
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// A claim whose launch installs no plugin is served on the contract it speaks, with no update
// round open: a Claude Code role's plugin is its pod image's own claude-envoy, so no relaunch of
// this daemon moves its contract — the stale-plugin lane posts it nothing and its registration
// stands — and the refusal's own sentence, that the daemon is relaunching this process onto the
// current plugin, would never come true. Refused instead, such a worker would lose its ready,
// its grants and everything a grant bears from the daemon's boot until a round over its pod,
// which a release that changes no image never opens.
//
// The claim a launch does install a plugin for is the control: the same contract, the same
// window, and the 409 the stale-caller rule has always answered.
func TestAClaimWhoseLaunchInstallsNoPluginIsServedOnItsOldContract(t *testing.T) {
	claudeRole := claim.RoleImplementer
	h := newNoInstallHarness(t, func(_ context.Context, c supervise.Claim) (bool, error) { return c.Role == claudeRole, nil })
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
			h.makeStaleReplacement(t, token, session, current.Secret, stale)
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
				wantRefusal(t, ready, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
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

// A replacement launch that still registers an old plugin is refused on
// ready and grants, naming the stale and current contracts.
func TestStaleClaimIsRefusedOnReadyAndGrantsAndLogsAWarn(t *testing.T) {
	h, logs := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registerContract(boot, session, DaemonAPIVersion(), true)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, token, session, current.Secret, stale)
	sentence := claim.StalePluginContract(stale, DaemonAPIVersion()).Message

	wantRefusal(t,
		h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: token, SessionID: session, Secret: current.Secret, Generation: current.Generation,
		}, nil),
		http.StatusConflict, sentence)

	grantsRecorder := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: session, Secret: current.Secret, Tree: "LEGION-208", Issue: "LEGION-208",
	}, nil)
	refusedSaying(t, grantsRecorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", sentence)

	logged := logs.String()
	if !strings.Contains(logged, `"msg":"api: refused a call from a process on another plugin contract"`) {
		t.Fatalf("logs %s do not carry the refusal's Warn line", logged)
	}
	if !strings.Contains(logged, fmt.Sprintf(`"pluginContract":%d`, stale)) ||
		!strings.Contains(logged, fmt.Sprintf(`"daemonApiVersion":%d`, DaemonAPIVersion())) {
		t.Fatalf("logs %s do not name both contracts", logged)
	}
	if strings.Contains(logged, current.Secret) {
		t.Fatalf("logs %s carry the claim's secret", logged)
	}
}

// A claim's grant, minted while it was current, is refused on handoff/complete once the claim has
// gone stale — a daemon restart that recorded no relaunch for it in this harness (see
// harness.makeStale) — with the same sentence and code the grants route answers with. Its agent
// has registered and not yet said it is ready, which is where this refusal belongs: a stale claim
// that is ready, idle or in a turn is served (staleClaim).
func TestStaleClaimIsRefusedOnHandoffComplete(t *testing.T) {
	github := newHandoffGitHub(t)
	h, _ := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newRegisteredClaim(t, h, "LEGION-208", claim.RoleImplementer)
	grantID := implementer.grant(t)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, implementer.token, implementer.session, implementer.secret, stale)

	recorder := h.complete(HandoffCompleteRequest{GrantID: grantID, Summary: "implemented", Commit: "aabbcc"})
	refusedSaying(t, recorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
}

// newRegisteredClaim is role's claim of issue whose agent has registered on this daemon's
// contract and has not said it is ready: the one live state in which the worker routes refuse a
// stale claim (staleClaim).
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

// A stale, relaunchable claim in no update round whose worker is in a turn is served on ready, on
// grants and on handoff/complete: the stale-plugin lane holds that claim's relaunch until the turn
// ends (supervise's holdStaleRelaunch) so the turn can push what it has rather than lose it to a
// process ended where it stood, and grants are what mint the GitHub App token it pushes and hands
// off with. Refused, the turn would run on unable to push and unable to hand off, and its work
// would go with the relaunch the hold was waiting to start.
//
// The same calls from a claim registered and not yet ready are the control: all three are refused
// 409 STALE_PLUGIN_CONTRACT exactly as they always were.
func TestStaleClaimInATurnIsServedWhileItsRelaunchIsHeld(t *testing.T) {
	stale := DaemonAPIVersion() - 1
	for _, tc := range []struct {
		name  string
		claim func(*testing.T, *harness) liveClaim
		state supervise.ClaimState
	}{
		// newLiveClaim delivers the run's task and starts its turn through the machine, which is
		// the turn the stale-plugin lane holds the relaunch for.
		{name: "in a turn", state: supervise.StateWorking, claim: func(t *testing.T, h *harness) liveClaim {
			return newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
		}},
		{name: "registered and not yet ready", state: supervise.StateRegistered, claim: func(t *testing.T, h *harness) liveClaim {
			return newRegisteredClaim(t, h, "LEGION-208", claim.RoleTester)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			h, _ := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			tester := tc.claim(t, h)
			// Minted while the claim was current, so the control has a grant to complete with:
			// the grants route refuses it once it has gone stale.
			grantID := tester.grant(t)
			written := tester.report("test", 1)
			h.makeStaleReplacement(t, tester.token, tester.session, tester.secret, stale)
			c := h.stored(tester.token)
			if c.UpdateRound != "" {
				t.Fatalf("the claim is in round %q: this case proves nothing, since an open round serves a stale claim already", c.UpdateRound)
			}
			if c.State != tc.state {
				t.Fatalf("the claim is %s, want %s", c.State, tc.state)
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

			if tc.state != supervise.StateWorking {
				wantRefusal(t, ready, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)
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

// staleRegistrationGolden pins the sentence a registration on an older plugin contract is refused
// with, its two contract numbers written {plugin} and {daemon} so that the next contract entry
// leaves it true. internal/daemon's registration tests read the same file.
var staleRegistrationGolden = filepath.Join("testdata", "stale-registration.txt")

// wantStaleRegistration holds a registration's answer to the 409 a registration on contract
// plugin is refused with, and its sentence to staleRegistrationGolden, which `-update` writes from
// the daemon's answer.
func wantStaleRegistration(t *testing.T, answer *httptest.ResponseRecorder, plugin int) {
	t.Helper()
	if answer.Code != http.StatusConflict {
		t.Fatalf("the registration on contract %d = %d, want 409; body %s", plugin, answer.Code, answer.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil || len(body) != 1 {
		t.Fatalf("the registration's refusal %s is not one sentence: %v", answer.Body, err)
	}
	sentence := strings.NewReplacer(strconv.Itoa(DaemonAPIVersion()), "{daemon}", strconv.Itoa(plugin), "{plugin}").Replace(body["error"])
	testgolden.CheckText(t, staleRegistrationGolden, []byte(sentence+"\n"), *updateGolden,
		"go test ./internal/api/ -run '^TestANewLaunchRefusesItsFirstStaleRegistrationAndRelaunches$' -update")
}

func TestANewLaunchRefusesItsFirstStaleRegistrationAndRelaunches(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	generation := h.stored(token).Generation
	old := DaemonAPIVersion() - 1
	answer := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: "ses_stale_launch", OmpSessionFile: "/sessions/stale-launch.jsonl",
		AgentID: "agent-stale-launch", PluginContract: old,
	}, nil)
	wantStaleRegistration(t, answer, old)
	testwait.Eventually(t, "replacement for the launch whose registration was refused", func() bool {
		next := h.stored(token)
		return next.State == supervise.StateLaunching && next.Generation == generation+1
	})
}

// idleStale is a worker as a boot on a new contract finds it between two tasks: registered on
// this daemon's contract, handed a task whose turn has ended, and then recorded at the contract
// before this daemon's (harness.makeStale). Its grant was minted while it was current.
type idleStale struct {
	liveClaim
	contract   int
	generation uint64
	grant      string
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
	if stored.State != supervise.StateIdle || stored.UpdateRound != "" || stored.PluginContract != contract {
		t.Fatalf("the claim is %s in round %q at contract %d, want idle in no round at %d: this case proves nothing",
			stored.State, stored.UpdateRound, stored.PluginContract, contract)
	}
	return idleStale{liveClaim: c, contract: contract, generation: stored.Generation, grant: grant}
}

// An idle claim on an older plugin contract is relaunched by nothing until the daemon's next task
// to it, so each call its process makes in the meantime is served as a current claim's is, on
// every route that refuses a stale caller while its relaunch is under way. Refused, it would fail
// its phase reminder, hold its pod from the idle release, and leave the silence sweep to task
// every idle stale worker again. ready_for_update from a claim in no round is refused as a
// current claim's is, by the round it names (supervise.ErrForeignUpdateRound), and an undecodable
// body gets the 400 naming its field that a current claim's gets.
//
// The same process can retry its registration without making the daemon
// replace it. A new launch's stale registration has separate refusal coverage.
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
				adopted := h.stored(c.token)
				if adopted.State != supervise.StateIdle || adopted.Generation != c.generation || adopted.PluginContract != c.contract {
					t.Fatalf("registration retry moved the adopted process: %+v", adopted)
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

// An undecodable grants body (an unknown field, as 2026-10-12's "push" was) from a stale claim is
// refused the stale-caller 409; the identical body from a current claim gets today's 400 naming
// the field, logged with the route and the decoder's error.
func TestUndecodableGrantsBodyRefusesAStaleClaimButNamesTheFieldForACurrentOne(t *testing.T) {
	h, logs := newStaleHarness(t)
	body := func(session, secret string) string {
		return fmt.Sprintf(`{"sessionId":%q,"secret":%q,"tree":"LEGION-208","issue":"LEGION-208","push":true}`, session, secret)
	}

	staleToken, staleBoot := h.launch("LEGION-208", claim.RoleImplementer)
	staleSession := "ses_stale"
	staleCurrent := h.registerContract(staleBoot, staleSession, DaemonAPIVersion(), true)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, staleToken, staleSession, staleCurrent.Secret, stale)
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

// An undecodable claims/ready body (an unknown field) from a stale claim is refused the
// stale-caller 409, in the claim-route shape (claim.StalePluginContract, {"error": …}) rather than
// the grants route's Failure{Code}; the identical body from a current claim gets today's 400
// naming the field, exactly as the grants family's own undecodable body does
// (claimSecretCheck, the identity check ready and exit share).
func TestUndecodableReadyBodyRefusesAStaleClaimButNamesTheFieldForACurrentOne(t *testing.T) {
	h, _ := newStaleHarness(t)
	withClaim := func(token claim.Token, session, secret string) string {
		return fmt.Sprintf(`{"claimToken":%q,"sessionId":%q,"secret":%q,"generation":1,"push":true}`, token, session, secret)
	}

	staleToken, staleBoot := h.launch("LEGION-208", claim.RoleImplementer)
	staleSession := "ses_stale_ready"
	staleCurrent := h.registerContract(staleBoot, staleSession, DaemonAPIVersion(), true)
	stale := DaemonAPIVersion() - 1
	h.makeStaleReplacement(t, staleToken, staleSession, staleCurrent.Secret, stale)
	staleRecorder := h.request(http.MethodPost, "/legion/v1/claims/ready", withClaim(staleToken, staleSession, staleCurrent.Secret), nil)
	wantRefusal(t, staleRecorder, http.StatusConflict, claim.StalePluginContract(stale, DaemonAPIVersion()).Message)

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

// An undecodable handoff/complete body (an unknown field), naming a grant minted while the claim
// was current and still valid now that it has gone stale, is refused the stale-caller 409 in the
// grant-bearing shape (Failure{Code: "STALE_PLUGIN_CONTRACT"}); the identical body naming a
// current claim's grant gets today's 400 naming the field — redeemIdentityCheck, the identity
// check every grant-bearing route shares with the grants route's own claim form. The stale
// caller has registered and not yet said it is ready, since a stale claim that is ready, idle or
// in a turn is served (staleClaim).
func TestUndecodableHandoffCompleteBodyRefusesAStaleClaimButNamesTheFieldForACurrentOne(t *testing.T) {
	github := newHandoffGitHub(t)
	h, _ := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	stale := newRegisteredClaim(t, h, "LEGION-208", claim.RoleImplementer)
	staleGrant := stale.grant(t)
	h.makeStaleReplacement(t, stale.token, stale.session, stale.secret, DaemonAPIVersion()-1)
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

// A handoff/complete body whose summary holds a NUL character is an undecodable body like any
// other: from a stale claim it is refused the stale-caller 409 first, as the unknown field above
// is, and from a current claim it gets the decoder's 400 naming the string's place.
func TestNulHandoffCompleteBodyRefusesAStaleClaimButNamesTheStringForACurrentOne(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	stale := newRegisteredClaim(t, h, "LEGION-208", claim.RoleImplementer)
	staleGrant := stale.grant(t)
	h.makeStaleReplacement(t, stale.token, stale.session, stale.secret, DaemonAPIVersion()-1)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: staleGrant, Summary: "implemented" + nulText, Commit: "aabbcc"}),
		http.StatusConflict, "STALE_PLUGIN_CONTRACT")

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

// A stale registration's refusal is written out before its decision goes on to the relaunch's stop
// of the process that registered (registration): the route flushes it with its length stated, so
// the whole answer is on the wire at the flush, and no chunked tail is left to follow when the
// handler returns, by then racing that stop.
func TestAStaleRegistrationsRefusalIsFlushedWholeBeforeItsStop(t *testing.T) {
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

// GET /legion/v1/state refuses no reader on account of a stale claim: the stale-plugin rule is the
// claim routes', and the state route admits its readers by their credential alone (stateReader).
// The reader here is the stale claim itself, seeded as the stale-caller rule reads one (makeStale:
// recorded at the contract below the daemon's, live and holding its capability), presenting the
// secret its registration issued with its claim in Legion-Claim, as a plugin of contract entry
// 20261130025255 or later sends it. The control is the same secret with no claim named, which the
// route refuses: the read is admitted for the claim's credential, not for any bearer.
func TestStateRouteUntouchedForAStaleClaim(t *testing.T) {
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	current := h.registerContract(boot, "ses_implementer", DaemonAPIVersion(), true)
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

// A daemon that can relaunch nothing (PluginRelaunchable false, LEGION-164's degraded Kubernetes
// mode) refuses no call on account of a claim's stale contract: the same stale seed that gets a
// relaunchable daemon's ready refused (TestStaleClaimIsRefusedOnReadyAndGrantsAndLogsAWarn)
// succeeds here, since nothing relaunches the process and refusing it would stall an agent that
// works today.
func TestUnrelaunchableDaemonRefusesNoCallForAStaleClaim(t *testing.T) {
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_implementer"
	current := h.registerContract(boot, session, DaemonAPIVersion(), false)
	h.makeStaleReplacement(t, token, session, current.Secret, DaemonAPIVersion()-1)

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

// Wrong secret is still refused 403, exactly as today, regardless of the claim's recorded
// contract: the stale-caller refusal only ever replaces a 400 or runs after authentication, never
// before it.
func TestWrongSecretStillRefusedBeforeAnyStaleCheck(t *testing.T) {
	h, _ := newStaleHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registerContract(boot, "ses_implementer", DaemonAPIVersion()-1, true)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: "the wrong secret", Generation: 1,
	}, nil)

	wantRefusal(t, recorder, http.StatusForbidden, "Invalid session secret")
}
