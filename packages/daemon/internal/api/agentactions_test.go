package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// agentActionRoutes is two of the controller's four agent actions, each by its route and the
// words its refusal of the role `controller` gives.
var agentActionRoutes = []struct {
	name        string
	route       string
	invalidRole string
}{
	{"stop", "/legion/v1/agents/stop", stopOp.invalidRole},
	{"retry", "/legion/v1/agents/retry", retryOp.invalidRole},
}

// askAgentAction posts one of the controller's agent actions with a fresh controller grant.
func askAgentAction(t *testing.T, h *harness, route, issue string, role claim.Role) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, route, ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(role)}, nil)
}

// wantAgentActionAnswer holds a success of the controller's agent actions to its status and
// its body: the claim's state after the request.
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

// workingImplementer is readyImplementer in a turn: the claim stored working whose process the
// fake runtime answers for as running.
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

// Each of the two goes through the door fresh_session and compact share: a grant that is not
// the controller's is refused, the role `controller` names no claim, and a claim the daemon does
// not supervise is answered 404 (a deployment role with no supervised claim, `checker`, among them).
//
// The 404 is also the whole of the refusal of another project's claim. The door builds the token
// from the daemon's own project (claim.NewToken(s.project, …)), so a request can name an issue
// and a role and never a project: another project's claim reaches this daemon only as an issue it
// supervises no claim for, which is what LEGION-777's tester is here. That is the only form such
// a claim can take, so NO_CLAIM is the only answer it can get.
func TestTheControllersAgentActionsNeedAControllerGrantAClaimRoleAndAClaimOfItsProject(t *testing.T) {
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
				"role must be one of architect, planner, implementer, tester, reviewer, merger, or a role of this deployment; "+
					"the project's controller is none of them, and "+op.invalidRole)
			refused(t, askAgentAction(t, h, op.route, "LEGION-209", claim.Role("checker")),
				http.StatusNotFound, "NO_CLAIM")

			// Another project's claim: only an issue this daemon supervises no claim for.
			refused(t, askAgentAction(t, h, op.route, "LEGION-777", claim.RoleTester),
				http.StatusNotFound, "NO_CLAIM")

			if after := h.stored(token); after.State != before.State || after.Session != before.Session {
				t.Errorf("after the refused requests the claim is %s on session %q, want it %s on %q as before",
					after.State, after.Session, before.State, before.Session)
			}
		})
	}
}

// The controller's stop runs the operator's: the agent is stopped, and its claim released and
// retired. The controller's plain retry then starts a stopped phase worker through its issue's
// phase, as the operator's retry does, and asks for no fresh session.
func TestTheControllerStopsAnAgentAndRetriesIt(t *testing.T) {
	facts := &phaseRestarter{}
	h := freshSessionHarness(t, facts)
	token := readyImplementer(t, h)

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer),
		http.StatusOK, AgentActionResponse{State: "retired"})
	if got := h.stored(token); got.State != supervise.StateRetired || got.Session != "ses_implementer" {
		t.Fatalf("the stopped agent's claim is %s on session %q, want it retired with its session kept", got.State, got.Session)
	}

	// The issue holds no admission slot here, so the phase's start waits for one and the answer
	// names the wait (dispatch://INFRA-5649 R1).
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

// The retry reaches no agent in a turn, and refuses it before anything is asked in the code both
// recoveries give a claim stored working, with nothing of the claim changed.
func TestTheControllersRetryRefusesAnAgentInATurn(t *testing.T) {
	h := freshSessionHarness(t, &phaseRestarter{})
	token := workingImplementer(t, h)

	refusedSaying(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleImplementer),
		http.StatusConflict, claimInATurn,
		string(token)+" is stored working, and "+retryOp.name+" reaches no agent in a turn. "+retryOp.reaches+". "+wantAskAgainLater)
	m, _ := h.supervisor.Machine(token)
	if view := m.View(); view.State != supervise.StateWorking || view.SuspensionHeld {
		t.Fatalf("after the refusal the claim is %s with a suspension held %t, want it working with none", view.State, view.SuspensionHeld)
	}
}

// agentDoorAction is one of the four agent actions, by its route and the words its
// refusals name it by.
type agentDoorAction struct {
	name  string
	route string
	as    agentAction
}

// agentDoorActions is the four agent actions of the controller's door: the two the operator's
// `legion claims` gives the controller, and the two recoveries.
var agentDoorActions = []agentDoorAction{
	{"stop", "/legion/v1/agents/stop", stopOp},
	{"retry", "/legion/v1/agents/retry", retryOp},
	{"compact", "/legion/v1/claims/compact", compactOp},
	{"fresh_session", "/legion/v1/claims/fresh-session", freshSessionOp},
}

// treeArchitect is LEGION-208's root architect, live and in a turn as it is when it calls its
// tool, with the tree's root recorded. LEGION-209, the child readyImplementer works, is recorded
// in the same tree (workingIssue), so it is an issue this architect owns.
func treeArchitect(t *testing.T, h *harness) liveClaim {
	t.Helper()
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedTree(t, h, "LEGION-208")
	return architect
}

// askAsArchitect posts one of the four agent actions with a fresh grant of architect's.
func askAsArchitect(t *testing.T, h *harness, architect liveClaim, route, issue string, role claim.Role) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, route, ClaimRequest{GrantID: architect.grant(t), Issue: issue, Role: string(role)}, nil)
}

// An architect's grant opens none of the four agent actions — stop, retry, compact and
// fresh_session — not even on an agent of an issue it owns: each refuses it 403
// CONTROLLER_REQUIRED, in the words its door gives every grant that is not the controller's,
// before the claim is looked up, and nothing of the claim changes and nothing reaches the
// runtime. Each row starts from an agent its action would change if the architect were served:
// the stop, the compaction and the fresh session from a ready worker, and the retry from one the
// operator stopped.
//
// The negative control is agentDoor taking an architect's grant for an agent of an issue it owns,
// as it did at 5205ab53: each row is then served, and the claim changes.
func TestAnArchitectsGrantIsRefusedAtEveryAgentDoor(t *testing.T) {
	stopped := func(t *testing.T, h *harness) claim.Token {
		t.Helper()
		token := readyImplementer(t, h)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		return token
	}
	// agents is, for each action, the agent the action would change if the architect were
	// served.
	agents := map[string]func(t *testing.T, h *harness) claim.Token{
		"stop":          readyImplementer,
		"retry":         stopped,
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
