package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func compactHarness(t *testing.T, backend func(claim.Role) runtime.Backend) *harness {
	t.Helper()
	return compactHarnessLogging(t, backend, nil)
}

func compactHarnessLogging(t *testing.T, backend func(claim.Role) runtime.Backend, log *slog.Logger) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{&phaseRestarter{}}, Backend: backend, Log: log,
	}).Handler
	return h
}

type compactDoor struct {
	name string
	by   supervise.Asker
	ask  func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder
}

func compactDoors() []compactDoor {
	return []compactDoor{
		{"the operator's claims compact", supervise.AskedByOperator, func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder {
			t.Helper()
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(freshSessionToken(t, issue, role))+"/compact", nil)
		}},
		{"the controller's compact", supervise.AskedByController, func(t *testing.T, h *harness, issue string, role claim.Role) *httptest.ResponseRecorder {
			t.Helper()
			grant := controllerGrant(t, h)
			return h.request(http.MethodPost, "/legion/v1/claims/compact",
				ClaimRequest{GrantID: grant.GrantID, Issue: issue, Role: string(role)}, nil)
		}},
	}
}

func connected(h *harness, token claim.Token) *fake.Conn {
	conn := fake.NewConn()
	h.conns.Register(token, conn)
	return conn
}

func settled(h *harness, token claim.Token) {
	m, _ := h.supervisor.Machine(token)
	testwait.Returns(h.t, "the machine's decisions in flight to end", m.Wait)
}

func decodeCompaction(t *testing.T, recorder *httptest.ResponseRecorder) CompactResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the compaction = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer CompactResponse
	decodeInto(t, recorder, &answer)
	return answer
}

func TestACompactionKeepsTheSession(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			orders := &fakeOrders{done: true}
			h, token := orderHarness(t, orders)
			before := h.stored(token)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			if answer := decodeCompaction(t, recorder); !answer.Compacted || answer.Reason != "" {
				t.Fatalf("the compaction answered %+v, want it compacted with no reason", answer)
			}
			settled(h, token)
			after := h.stored(token)
			if after.Session != before.Session || after.SessionFile != before.SessionFile {
				t.Errorf("the compaction left session %q (%q), want the session it had, %q (%q)",
					after.Session, after.SessionFile, before.Session, before.SessionFile)
			}
			if after.State != before.State {
				t.Errorf("the compacted claim is %s, want %s as before", after.State, before.State)
			}
			if got := len(orders.given); got != 1 {
				t.Fatalf("the launcher got %d orders, want one compaction", got)
			}
		})
	}
}

func TestACompactionRefusedForAClaimInATurnNamesTheCompaction(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, nil)
			token := readyImplementer(t, h)
			connected(h, token)
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start the turn: %v", err)
			}

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			refusedSaying(t, recorder, http.StatusConflict, claimInATurn,
				inATurnRefusal(token, "Oh My Pi refuses a compaction's handoff in that turn", wantCompactionReaches))
		})
	}
}

func TestACompactionIsRefusedForAnEndedAStoppedAndAFailedClaimNamingFreshSession(t *testing.T) {
	t.Parallel()
	for _, tc := range freshSessionCases() {
		if tc.name == "an idle phase worker" || tc.name == "an idle root architect" {
			continue
		}
		for _, door := range compactDoors() {
			t.Run(tc.name+": "+door.name, func(t *testing.T) {
				h := compactHarness(t, nil)
				token := tc.start(t, h)
				connected(h, token)
				state := h.stored(token).State

				recorder := door.ask(t, h, tc.issue, tc.role)

				refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
					string(token)+" is "+string(state)+", so it runs no Oh My Pi session to compact; "+
						freshSessionName+" starts it again instead")
			})
		}
	}
}

func TestACompactionOfAStoppedControllerNamesItsKeeperRatherThanFreshSession(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchController()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop the controller = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if state := h.stored(token).State; state != supervise.StateQueued {
		t.Fatalf("the stopped controller is %s, want it queued: the state the keeper launches again", state)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
		string(token)+" is queued, so it runs no Oh My Pi session to compact; "+
			controllerKeeperName+" starts it again instead")
	if strings.Contains(recorder.Body.String(), "fresh_session") {
		t.Errorf("the refusal is %s, want it to name no fresh session: that door refuses the controller", recorder.Body)
	}
}

func TestACompactionIsRefusedForAClaimWhoseLaunchIsInFlight(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	if got := h.stored(token).State; got != supervise.StateLaunching {
		t.Fatalf("the launched worker is %s, want launching", got)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refused(t, recorder, http.StatusConflict, claimUnsettled)
}

func seedCompactionBackend(t *testing.T, h *harness, token claim.Token, backend runtime.Backend, sessionFile string) {
	t.Helper()
	c := h.stored(token)
	c.SessionRun.Backend, c.SessionFile = backend, sessionFile
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatalf("record the session backend for %s: %v", token, err)
	}
	h.supervisor.restart(t, token)
}

func TestACompactionIsRefusedForAClaudeCodeClaim(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := compactHarness(t, func(role claim.Role) runtime.Backend {
				if role == claim.RoleImplementer {
					return runtime.BackendClaude
				}
				return runtime.BackendOmp
			})
			token := readyImplementer(t, h)
			seedCompactionBackend(t, h, token, runtime.BackendClaude, h.stored(token).SessionFile)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			refusedSaying(t, recorder, http.StatusConflict, claimNotOnOmp,
				string(token)+" runs on Claude Code, which has no Oh My Pi session to compact; "+
					freshSessionName+" is what starts it again")
		})
	}
}

func TestACompactionIsRefusedForACodexClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		recorded   runtime.Backend
		configured runtime.Backend
	}{
		{"recorded Codex with Oh My Pi configured", runtime.BackendCodex, runtime.BackendOmp},
		{"Codex configured without a recorded backend", "", runtime.BackendCodex},
	} {
		for _, door := range compactDoors() {
			t.Run(tc.name+": "+door.name, func(t *testing.T) {
				h := compactHarness(t, func(claim.Role) runtime.Backend { return tc.configured })
				token := readyImplementer(t, h)
				seedCompactionBackend(t, h, token, tc.recorded, "")
				before := h.stored(token)
				if before.State != supervise.StateReady || before.Session == "" {
					t.Fatalf("the Codex claim is %s with session %q, want a ready session", before.State, before.Session)
				}

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

				refusedSaying(t, recorder, http.StatusConflict, "CLAIM_NOT_ON_OMP",
					string(token)+" runs on Codex, which has no Oh My Pi session to compact; "+
						freshSessionName+" is what starts it again")
				if after := h.stored(token); after.State != before.State || after.Session != before.Session || after.Generation != before.Generation {
					t.Errorf("the refused claim is %s on session %q at generation %d, want %s on %q at generation %d",
						after.State, after.Session, after.Generation, before.State, before.Session, before.Generation)
				}
			})
		}
	}
}

func TestACompactionRefusalUsesTheRunningOhMyPiBackendAfterAConfigMove(t *testing.T) {
	t.Parallel()
	for _, door := range compactDoors() {
		t.Run(door.name, func(t *testing.T) {
			configured := runtime.BackendOmp
			h := compactHarness(t, func(claim.Role) runtime.Backend { return configured })
			token := readyImplementer(t, h)
			if before := h.stored(token); before.State != supervise.StateReady || before.SessionRun.Backend != runtime.BackendOmp {
				t.Fatalf("the claim is %s on %q, want a ready Oh My Pi session", before.State, before.SessionRun.Backend)
			}
			configured = runtime.BackendClaude

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

			if message := refused(t, recorder, http.StatusConflict, claimUnsettled); !strings.Contains(message, "has no open conversation") {
				t.Fatalf("the refusal says %q, want it to say that the agent has no open conversation", message)
			}
		})
	}
}

func TestACompactionNamesTheGenerationThatWasCheckedWhenTheAgentWasReplacedSince(t *testing.T) {
	t.Parallel()
	orders := &fakeOrders{done: true}
	h, token := orderHarness(t, orders)
	next := h.stored(token).Generation + 1
	h.serveWith(Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(),
		AgentRun: func(claim.Token, uint64) bool { return true }, AgentOrders: orders,
		ProjectReleaseHolds: func() bool {
			h.runtime.ScriptSpawn(fake.SpawnResult{Locator: podLocator(token, "the-next-pod", next)})
			h.relaunch(token)
			h.ready(token, "ses_next", next)
			return false
		},
	})

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	if after := h.stored(token); after.State != supervise.StateReady || after.Generation != next {
		t.Fatalf("the relaunched claim is %s at generation %d, want ready at %d", after.State, after.Generation, next)
	}
	refused(t, recorder, http.StatusConflict, orderOutcomeNotKnown)
	if len(orders.given) != 0 {
		t.Errorf("the next agent of the claim got %q, want the order to name the agent that was checked", orders.given)
	}
}

func TestTheControllersCompactRefusesTheRoleController(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	grant := controllerGrant(t, h)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: "controller"}, nil)

	refusedSaying(t, recorder, http.StatusBadRequest, "INVALID_ROLE",
		"role must be one of architect, planner, implementer, tester, reviewer, merger, or a role of the issue's plan; "+
			"the project's controller is none of them, and the controller does not compact its own session")
}

func TestTheControllersCompactNeedsAControllerGrantAndAClaim(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	h.registered(h.bootToken(token), "ses_implementer")

	refused(t, h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: "never-minted", Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil),
		http.StatusForbidden, "GRANT_UNAVAILABLE")

	refused(t, h.request(http.MethodPost, "/legion/v1/claims/compact",
		ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-777", Role: string(claim.RoleTester)}, nil),
		http.StatusNotFound, "NO_CLAIM")
}

func TestACompactionRefusedForAClaimThatIsNotReadyNamesWhatIsWrong(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	h.registered(h.bootToken(token), "ses_implementer")
	connected(h, token)
	if got := h.stored(token).State; got != supervise.StateRegistered {
		t.Fatalf("the launched worker is %s, want registered", got)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
		unsettledRefusal(token, supervise.StateRegistered, wantCompactionReaches))
}

func TestACompactionOfAReadyClaimThatNoLauncherRunsSaysItHasNoOpenConversation(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := readyImplementer(t, h)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)
	if message := refused(t, recorder, http.StatusConflict, claimUnsettled); !strings.Contains(message, "has no open conversation") {
		t.Fatalf("the refusal says %q, want it to say that the agent has no open conversation", message)
	}
	if after := h.stored(token); after.State != supervise.StateReady {
		t.Errorf("the refused claim is %s, want the ready it was", after.State)
	}
}

func TestACompactionsReasonIsBoundedBeforeItReachesTheCaller(t *testing.T) {
	t.Parallel()
	h, token := orderHarness(t, &fakeOrders{reason: "Nothing to hand off. " + strings.Repeat("and here is why at length. ", 200)})

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	answer := decodeCompaction(t, recorder)
	if len(answer.Reason) > reasonBound+len("…") {
		t.Fatalf("the answer carried %d bytes of reason, want at most %d", len(answer.Reason), reasonBound+len("…"))
	}
	if !strings.HasPrefix(answer.Reason, "Nothing to hand off.") {
		t.Fatalf("the answer's reason is %q, want it to start with what Oh My Pi said", answer.Reason)
	}
	if !strings.HasSuffix(answer.Reason, "…") {
		t.Fatalf("the answer's reason is %q, want the cut marked so a reader sees the sentence did not end", answer.Reason)
	}
}

func TestACompactionOfAControllerFailedForCyberPolicyNamesItsKeeper(t *testing.T) {
	t.Parallel()
	h := compactHarness(t, nil)
	token := claim.ControllerToken(testProject)
	if _, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Role: claim.RoleController, Generation: 1, State: supervise.StateFailed,
		Session: "ses_controller", SessionFile: "/tmp/controller.jsonl", FailureCause: supervise.CauseCyberPolicy,
		Failure: "a provider error that cannot clear ended this claim's turn: OpenAI's cyber_policy refusal of this session's content",
	}); err != nil {
		t.Fatalf("create the failed controller: %v", err)
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/compact", nil)

	refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
		string(token)+" is failed, so it runs no Oh My Pi session to compact; "+
			controllerKeeperName+" starts it again instead")
	if strings.Contains(recorder.Body.String(), "legion claims retry") {
		t.Errorf("the refusal is %s, want it to name no operator's retry: the keeper retries this controller", recorder.Body)
	}
}
