package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var agentActionRoutes = []struct {
	name        string
	route       string
	invalidRole string
}{
	{"stop", "/legion/v1/agents/stop", stopOp.invalidRole},
	{"retry", "/legion/v1/agents/retry", retryOp.invalidRole},
	{"suspend", "/legion/v1/agents/suspend", suspendOp.invalidRole},
	{"resume", "/legion/v1/agents/resume", resumeOp.invalidRole},
}

func askAgentAction(t *testing.T, h *harness, route, issue string, role claim.Role) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, route, ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(role)}, nil)
}

func TestAgentDoorReleasesItsClaimPin(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	readyImplementer(t, h)
	grant := controllerGrant(t, h)
	released := 0
	h.supervisor.mu.Lock()
	h.supervisor.onRelease = func() { released++ }
	h.supervisor.mu.Unlock()
	recorder := h.request(http.MethodPost, "/legion/v1/agents/stop",
		ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d; body %s", recorder.Code, recorder.Body)
	}
	if released != 1 {
		t.Errorf("the agent request released %d pins, want one", released)
	}
}

func wantAgentActionAnswer(t *testing.T, recorder *httptest.ResponseRecorder, status int, want AgentActionResponse) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var got AgentActionResponse
	decodeInto(t, recorder, &got)
	if got != want {
		t.Fatalf("answer = %+v, want %+v", got, want)
	}
}

func operatorSuspendedImplementer(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := readyImplementer(t, h)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's suspend = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	return token
}

func controllerSuspendedImplementer(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := readyImplementer(t, h)
	if recorder := askAgentAction(t, h, "/legion/v1/agents/suspend", "LEGION-209", claim.RoleImplementer); recorder.Code != http.StatusOK {
		t.Fatalf("the controller's suspend = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(token); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByController {
		t.Fatalf("the worker is %s suspended by %q, want it suspended by the controller", got.State, got.SuspendedBy)
	}
	return token
}

func workingImplementer(t *testing.T, h *harness) claim.Token {
	t.Helper()
	token := readyImplementer(t, h)
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start %s's turn: %v", token, err)
	}
	if got := m.View().State; got != supervise.StateWorking {
		t.Fatalf("the worker is %s, want working", got)
	}
	return token
}

func TestTheControllersAgentActionsNeedAControllerGrantAClaimRoleAndAClaimOfItsProject(t *testing.T) {
	t.Parallel()
	for _, op := range agentActionRoutes {
		t.Run(op.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
			registered := h.registered(h.bootToken(token), "ses_implementer")
			var worker GrantResponse
			minted := h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
				SessionID: "ses_implementer", Secret: registered.Secret, Tree: "LEGION-208", Issue: "LEGION-209",
			}, nil)
			if minted.Code != http.StatusOK {
				t.Fatalf("mint the worker's grant = %d; body %s", minted.Code, minted.Body)
			}
			decodeInto(t, minted, &worker)
			before := h.stored(token)

			refused(t, h.request(http.MethodPost, op.route,
				ClaimRequest{GrantID: worker.GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil),
				http.StatusForbidden, "CONTROLLER_REQUIRED")

			refusedSaying(t, askAgentAction(t, h, op.route, "LEGION-209", claim.RoleController),
				http.StatusBadRequest, "INVALID_ROLE",
				"role must be one of architect, planner, implementer, tester, reviewer, merger, or a role of the issue's plan; "+
					"the project's controller is none of them, and "+op.invalidRole)
			refused(t, askAgentAction(t, h, op.route, "LEGION-209", claim.Role("checker")),
				http.StatusNotFound, "NO_CLAIM")

			refused(t, askAgentAction(t, h, op.route, "LEGION-777", claim.RoleTester),
				http.StatusNotFound, "NO_CLAIM")

			if after := h.stored(token); after.State != before.State || after.Session != before.Session {
				t.Errorf("after the refused requests the claim is %s on session %q, want it %s on %q as before",
					after.State, after.Session, before.State, before.Session)
			}
		})
	}
}

func TestTheControllerSuspendsAnAgentAsItsOwnAndResumesIt(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	token := readyImplementer(t, h)

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/suspend", "LEGION-209", claim.RoleImplementer),
		http.StatusOK, AgentActionResponse{State: "suspended", SuspendedBy: "controller"})
	stored := h.stored(token)
	if stored.State != supervise.StateSuspended || stored.SuspendedBy != supervise.SuspendedByController || stored.Session != "ses_implementer" {
		t.Fatalf("the claim is stored %s suspended by %q on session %q, want it suspended by the controller on ses_implementer",
			stored.State, stored.SuspendedBy, stored.Session)
	}
	if !stored.RuleHolds() {
		t.Fatal("the controller's suspension does not hold against the daemon's rules")
	}

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/resume", "LEGION-209", claim.RoleImplementer),
		http.StatusAccepted, AgentActionResponse{State: "launching"})
	startEnded(h, token)
	if resume := h.runtime.CallsOf("Resume"); len(resume) != 1 {
		t.Fatalf("the resume made %d resumes of the session, want 1", len(resume))
	}
}

func TestTheControllersSuspensionOfAnAgentInATurnIsHeldForTheTurn(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	token := workingImplementer(t, h)

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/suspend", "LEGION-209", claim.RoleImplementer),
		http.StatusAccepted, AgentActionResponse{State: "working", SuspensionHeld: true, SuspensionHeldBy: "controller"})
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	if got := h.stored(token); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByController {
		t.Fatalf("after the turn the claim is %s suspended by %q, want it suspended by the controller", got.State, got.SuspendedBy)
	}
}

func TestTheControllerStopsAnAgentAndRetriesIt(t *testing.T) {
	t.Parallel()
	facts := &phaseRestarter{}
	h := freshSessionHarness(t, facts)
	token := readyImplementer(t, h)

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer),
		http.StatusOK, AgentActionResponse{State: "retired", Claim: string(token)})
	if got := h.stored(token); got.State != supervise.StateRetired || got.Session != "ses_implementer" {
		t.Fatalf("the stopped agent's claim is %s on session %q, want it retired with its session kept", got.State, got.Session)
	}

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleImplementer),
		http.StatusAccepted, AgentActionResponse{State: "retired", PhaseNotRestarted: string(token) + " stays retired, and the start of its phase implementing " +
			"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state"})
	applied := facts.recorded()
	if len(applied) != 1 {
		t.Fatalf("the retry applied %#v, want the phase's restart alone", applied)
	}
	restart, ok := applied[0].(intake.RestartPhase)
	if !ok || restart.Issue != "LEGION-209" || restart.Role != claim.RoleImplementer || restart.FreshSession {
		t.Fatalf("the retry applied %#v, want LEGION-209's implementing restarted with no fresh session", applied[0])
	}
	if got := h.stored(token).Session; got != "ses_implementer" {
		t.Errorf("after the retry the claim records session %q, want the session it had: a plain retry keeps it", got)
	}
}

func TestTheControllersRetryAndResumeRefuseAnAgentInATurn(t *testing.T) {
	t.Parallel()
	for _, op := range []struct {
		route string
		op    agentAction
	}{
		{"/legion/v1/agents/retry", retryOp},
		{"/legion/v1/agents/resume", resumeOp},
	} {
		t.Run(op.op.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token := workingImplementer(t, h)

			refusedSaying(t, askAgentAction(t, h, op.route, "LEGION-209", claim.RoleImplementer),
				http.StatusConflict, claimInATurn,
				string(token)+" is stored working, and "+op.op.name+" reaches no agent in a turn. "+op.op.reaches+". "+wantAskAgainLater)
			m, _ := h.supervisor.Machine(token)
			if view := m.View(); view.State != supervise.StateWorking || view.SuspensionHeld {
				t.Fatalf("after the refusal the claim is %s with a suspension held %t, want it working with none", view.State, view.SuspensionHeld)
			}
		})
	}
}

var controllerHoldActions = slices.DeleteFunc(slices.Clone(agentDoorActions), func(op agentDoorAction) bool {
	return op.as.controllerPassesHold
})

func operatorHoldRefusal(token claim.Token, operation, caller string) string {
	return string(token) + " is held by the operator's own suspension, which only the operator lifts, so " + operation +
		" by " + caller + " is refused and nothing of the claim changed. Ask the operator: `legion claims resume --claim " +
		string(token) + "` is theirs to run"
}

func operatorLifts(token claim.Token) string {
	return "it is held by the operator's own suspension, which only the operator lifts. Ask the operator: `legion claims resume --claim " +
		string(token) + "` is theirs to run"
}

func operatorHeldCompactionRefusal(token claim.Token) string {
	return string(token) + " has a suspension held over it, and a compaction reaches no agent a suspension waits over, whatever state it is in; " +
		operatorLifts(token)
}

func TestTheControllerCannotGetPastTheOperatorsSuspension(t *testing.T) {
	t.Parallel()
	for _, op := range controllerHoldActions {
		t.Run(op.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token := operatorSuspendedImplementer(t, h)
			before := h.stored(token)

			refusedSaying(t, askAgentAction(t, h, op.route, "LEGION-209", claim.RoleImplementer),
				http.StatusConflict, suspendedByOperator, operatorHoldRefusal(token, op.as.name, "the controller"))
			after := h.stored(token)
			if after.State != supervise.StateSuspended || after.SuspendedBy != supervise.SuspendedByOperator || after.Session != before.Session {
				t.Fatalf("after the refusal the claim is %s suspended by %q on session %q, want it suspended by the operator on %q",
					after.State, after.SuspendedBy, after.Session, before.Session)
			}
			if resumes := h.runtime.CallsOf("Resume"); len(resumes) != 0 {
				t.Fatalf("the refused request resumed the session %d times, want none", len(resumes))
			}

			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("the operator's resume = %d, want 202, its start under way (dispatch://INFRA-5649 R4); body %s", recorder.Code, recorder.Body)
			}
			if got := h.stored(token).State; got != supervise.StateLaunching {
				t.Fatalf("after the operator's resume the claim is %s, want launching", got)
			}
		})
	}
}

type runnerExitActionStore struct {
	supervise.Store
	db                   *store.Store
	denyClearance        bool
	clearOnLaunchControl bool
}

func (s *runnerExitActionStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	pending, err := s.db.RunnerWritePending(ctx, c.Token)
	if err != nil {
		return err
	}
	if pending {
		if s.clearOnLaunchControl {
			if err := s.db.FinishRunnerWrite(ctx, c.Token); err != nil {
				return err
			}
			return s.Store.CheckLaunch(ctx, c)
		}
		return errors.New("the fixture's runner exit is unconfirmed")
	}
	return s.Store.CheckLaunch(ctx, c)
}

func (s *runnerExitActionStore) ClearRunnerWriteForControllerResume(ctx context.Context, token claim.Token) error {
	if s.denyClearance {
		return nil // Model forgetting the durable clearance, not refusing the authenticated request.
	}
	return s.db.FinishRunnerWrite(ctx, token)
}

func runnerExitActionHarness(t *testing.T, denyClearance bool) *harness {
	t.Helper()
	h := freshSessionHarness(t, &phaseRestarter{})
	setRunnerExitActionStore(h, denyClearance, false)
	return h
}

func setRunnerExitActionStore(h *harness, denyClearance, clearOnLaunchControl bool) {
	gate := &runnerExitActionStore{
		Store: h.supervisor.deps.Store, db: h.store, denyClearance: denyClearance, clearOnLaunchControl: clearOnLaunchControl,
	}
	// Like daemon.pruningStore, this wrapper exposes only supervise.Store's methods, not
	// the reservation clearer. The actual supervisor callback must work through that shape.
	h.supervisor.deps.Store = struct{ supervise.Store }{Store: gate}
	h.supervisor.deps.ClearRunnerExitFence = gate.ClearRunnerWriteForControllerResume
}

func reserveRunnerExitForAction(t *testing.T, h *harness, token claim.Token) {
	t.Helper()
	if ok, err := h.store.BeginRunnerWrite(h.ctx, token); err != nil || !ok {
		t.Fatalf("record the unconfirmed exit for %s: %t, %v", token, ok, err)
	}
}

func TestTheControllersResumeClearsOnlyTheRunnerExitFenceUnderAnOperatorSuspension(t *testing.T) {
	for _, tc := range []struct {
		name          string
		bypassHold    bool
		denyClearance bool
		wantViolation string
	}{
		{name: "control bypassing only the operator hold", bypassHold: true, wantViolation: "controller launched the worker"},
		{name: "control omitting only the durable clearance", denyClearance: true, wantViolation: "runner exit remains fenced"},
		{name: "clearance without launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := runnerExitActionHarness(t, tc.denyClearance)
			token := operatorSuspendedImplementer(t, h)
			before := h.stored(token)
			reserveRunnerExitForAction(t, h, token)
			if tc.bypassHold {
				// Remove only the operator's authority in this scratch claim and reload the real
				// machine. Keep the session, state, authenticated actor and runner reservation.
				bypassed := before
				bypassed.SuspendedBy = supervise.SuspendedByDaemon
				if err := h.store.PutClaim(h.ctx, bypassed); err != nil {
					t.Fatal(err)
				}
				h.supervisor.restart(t, token)
			}
			machine, _ := h.supervisor.Machine(token)
			launches := func() int { return len(h.runtime.CallsOf("Resume")) + len(h.runtime.CallsOf("Spawn")) }
			startsBefore := launches()
			recorder := askAgentAction(t, h, "/legion/v1/agents/resume", before.Issue, before.Role)
			machine.Wait()

			// The same assertion evaluates all three real HTTP actions and reads persistence,
			// not the fixture's clearance method or the API response alone.
			check := func() error {
				if got := launches() - startsBefore; got != 0 {
					return fmt.Errorf("controller launched the worker %d times", got)
				}
				var failure Failure
				if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
					return err
				}
				if recorder.Code != http.StatusConflict || failure.Code != suspendedByOperator ||
					failure.Error != operatorHoldRefusal(token, resumeOp.name, "the controller") {
					return fmt.Errorf("controller's refusal = %d %+v; want unchanged operator refusal", recorder.Code, failure)
				}
				after := h.stored(token)
				if after.State != before.State || after.SuspendedBy != before.SuspendedBy ||
					after.Session != before.Session || after.Generation != before.Generation {
					return fmt.Errorf("controller changed the held claim: %s, %s, %s, generation %d", after.State, after.SuspendedBy, after.Session, after.Generation)
				}
				pending, err := h.store.RunnerWritePending(h.ctx, token)
				if err != nil {
					return err
				}
				if pending {
					return errors.New("runner exit remains fenced")
				}
				return nil
			}
			err := check()
			if tc.wantViolation != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantViolation) {
					t.Fatalf("control reported %v, want a violation naming %q", err, tc.wantViolation)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			operator := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil)
			if operator.Code != http.StatusAccepted {
				t.Fatalf("operator's resume = %d; want 202, body %s", operator.Code, operator.Body)
			}
			testwait.Eventually(t, "the operator's one launch", func() bool { return launches() > startsBefore })
			if got := launches() - startsBefore; got != 1 || len(h.runtime.CallsOf("Resume")) != 1 {
				t.Fatalf("operator launched the worker %d times, want exactly one resume", got)
			}
		})
	}
}

func TestTheControllersResumeDoesNotClearRunnerExitForALiveHeldSuspension(t *testing.T) {
	h := runnerExitActionHarness(t, false)
	token := workingImplementer(t, h)
	if r := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); r.Code != http.StatusAccepted {
		t.Fatalf("operator's held suspension = %d; want 202, body %s", r.Code, r.Body)
	}
	reserveRunnerExitForAction(t, h, token)
	refusedSaying(t, askAgentAction(t, h, "/legion/v1/agents/resume", "LEGION-209", claim.RoleImplementer),
		http.StatusConflict, suspendedByOperator, operatorHoldRefusal(token, resumeOp.name, "the controller"))
	if pending, err := h.store.RunnerWritePending(h.ctx, token); err != nil || !pending {
		t.Fatalf("the working claim's fence = %t, %v; want it untouched", pending, err)
	}
	if got := len(h.runtime.CallsOf("Resume")); got != 0 {
		t.Fatalf("the controller resumed a working claim %d times, want none", got)
	}
}

func TestTheControllerCannotGetPastTheOperatorsHeldSuspension(t *testing.T) {
	t.Parallel()
	for _, op := range controllerHoldActions {
		t.Run(op.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token := workingImplementer(t, h)
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
				t.Fatalf("the operator's suspend of an agent in a turn = %d, want 202; body %s", recorder.Code, recorder.Body)
			}
			calls := len(h.runtime.Calls())

			refusedSaying(t, askAgentAction(t, h, op.route, "LEGION-209", claim.RoleImplementer),
				http.StatusConflict, suspendedByOperator, operatorHoldRefusal(token, op.as.name, "the controller"))
			m, _ := h.supervisor.Machine(token)
			if view := m.View(); view.State != supervise.StateWorking || !view.SuspensionHeld ||
				view.SuspensionHeldBy != supervise.SuspendedByOperator || view.Session != "ses_implementer" {
				t.Fatalf("the claim is %s on session %q holding a suspension %t by %q, want it working on ses_implementer under the operator's",
					view.State, view.Session, view.SuspensionHeld, view.SuspensionHeldBy)
			}
			if asked := h.runtime.Calls()[calls:]; len(asked) != 0 {
				t.Fatalf("the refused request asked the runtime %+v, want nothing", asked)
			}
		})
	}
}

func TestTheControllersCompactionIsNotRefusedTheOperatorsSuspension(t *testing.T) {
	t.Parallel()
	t.Run("landed", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		token := operatorSuspendedImplementer(t, h)

		recorder := askAgentAction(t, h, "/legion/v1/claims/compact", "LEGION-209", claim.RoleImplementer)

		refusedSaying(t, recorder, http.StatusConflict, claimNotRunning,
			string(token)+" is suspended, so it runs no Oh My Pi session to compact; "+operatorLifts(token))
		if strings.Contains(recorder.Body.String(), "fresh_session") {
			t.Errorf("the refusal is %s, want it to name no fresh session: the door refuses the controller's", recorder.Body)
		}
		if got := h.stored(token); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByOperator {
			t.Fatalf("the claim is %s suspended by %q, want it suspended by the operator as it was", got.State, got.SuspendedBy)
		}
	})

	t.Run("held for the turn's end", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		token := workingImplementer(t, h)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/suspend", nil); recorder.Code != http.StatusAccepted {
			t.Fatalf("the operator's suspend of an agent in a turn = %d, want 202; body %s", recorder.Code, recorder.Body)
		}

		recorder := askAgentAction(t, h, "/legion/v1/claims/compact", "LEGION-209", claim.RoleImplementer)

		refusedSaying(t, recorder, http.StatusConflict, claimInATurn, operatorHeldCompactionRefusal(token))
		if strings.Contains(recorder.Body.String(), "fresh_session") {
			t.Errorf("the refusal is %s, want it to name no fresh session: the door refuses the controller's", recorder.Body)
		}
		m, _ := h.supervisor.Machine(token)
		if view := m.View(); view.State != supervise.StateWorking || !view.SuspensionHeld || view.SuspensionHeldBy != supervise.SuspendedByOperator {
			t.Fatalf("the claim is %s holding a suspension %t by %q, want it working under the operator's", view.State, view.SuspensionHeld, view.SuspensionHeldBy)
		}
	})
}

func TestTheOperatorLiftsItsOwnSuspensionAndTheControllers(t *testing.T) {
	t.Parallel()
	t.Run("the operator's fresh session of its own suspension", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		token := operatorSuspendedImplementer(t, h)
		recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})
		if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
			t.Fatalf("the operator's fresh session = %d, want it run; body %s", recorder.Code, recorder.Body)
		}
		if got := h.stored(token); got.State != supervise.StateLaunching || got.Session != "" {
			t.Fatalf("the claim is %s on session %q, want it launching in a new session", got.State, got.Session)
		}
	})

	t.Run("the operator's resume of the controller's suspension", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		token := controllerSuspendedImplementer(t, h)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil); recorder.Code != http.StatusAccepted {
			t.Fatalf("the operator's resume = %d, want 202, its start under way (dispatch://INFRA-5649 R4); body %s", recorder.Code, recorder.Body)
		}
		if got := h.stored(token).State; got != supervise.StateLaunching {
			t.Fatalf("after the operator's resume the claim is %s, want launching", got)
		}
	})
}

func TestTheControllersFreshSessionLiftsItsOwnSuspension(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	token := controllerSuspendedImplementer(t, h)

	recorder := askAgentAction(t, h, "/legion/v1/claims/fresh-session", "LEGION-209", claim.RoleImplementer)

	if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
		t.Fatalf("the controller's fresh session = %d, want it run; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(token); got.State != supervise.StateLaunching || got.Session != "" {
		t.Fatalf("the claim is %s on session %q, want it launching in a new session", got.State, got.Session)
	}
}

type agentDoorAction struct {
	name  string
	route string
	as    agentAction
}

var agentDoorActions = []agentDoorAction{
	{"stop", "/legion/v1/agents/stop", stopOp},
	{"retry", "/legion/v1/agents/retry", retryOp},
	{"suspend", "/legion/v1/agents/suspend", suspendOp},
	{"resume", "/legion/v1/agents/resume", resumeOp},
	{"compact", "/legion/v1/claims/compact", compactOp},
	{"fresh_session", "/legion/v1/claims/fresh-session", freshSessionOp},
}

func treeArchitect(t *testing.T, h *harness) liveClaim {
	t.Helper()
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedTree(t, h, "LEGION-208")
	return architect
}

func askAsArchitect(t *testing.T, h *harness, architect liveClaim, route, issue string, role claim.Role) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, route, ClaimRequest{GrantID: architect.grant(t), Issue: issue, Role: string(role)}, nil)
}

func TestAnArchitectsGrantIsRefusedAtEveryAgentDoor(t *testing.T) {
	t.Parallel()
	stopped := func(t *testing.T, h *harness) claim.Token {
		t.Helper()
		token := readyImplementer(t, h)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		return token
	}
	agents := map[string]func(t *testing.T, h *harness) claim.Token{
		"stop":          readyImplementer,
		"retry":         stopped,
		"suspend":       readyImplementer,
		"resume":        controllerSuspendedImplementer,
		"compact":       readyImplementer,
		"fresh_session": readyImplementer,
	}
	if len(agents) != len(agentDoorActions) {
		t.Fatalf("the test names an agent for %d actions, want one for each of the door's %d", len(agents), len(agentDoorActions))
	}
	for _, op := range agentDoorActions {
		agent, named := agents[op.name]
		if !named {
			t.Fatalf("the test names no agent for the action %s", op.name)
		}
		t.Run(op.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			architect := treeArchitect(t, h)
			token := agent(t, h)
			before := h.stored(token)
			calls := len(h.runtime.Calls())

			refusedSaying(t, askAsArchitect(t, h, architect, op.route, "LEGION-209", claim.RoleImplementer),
				http.StatusForbidden, "CONTROLLER_REQUIRED", op.as.name+" requires a controller grant")

			if after := h.stored(token); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused request changed the claim:\nbefore %+v\nafter  %+v", before, after)
			}
			m, _ := h.supervisor.Machine(token)
			if view := m.View(); view.State != before.State || view.SuspensionHeld {
				t.Fatalf("the refused request left the claim %s with a suspension held %t, want it %s with none",
					view.State, view.SuspensionHeld, before.State)
			}
			if got := len(h.runtime.Calls()); got != calls {
				t.Fatalf("the refused request reached the runtime: %v", h.runtime.Methods()[calls:])
			}
		})
	}
}
