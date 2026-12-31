package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var agentActionRoutes = []struct {
	name        string
	route       string
	invalidRole string
}{
	{"stop", "/legion/v1/agents/stop", stopOp.invalidRole},
	{"retry", "/legion/v1/agents/retry", retryOp.invalidRole},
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

func TestTheControllerStopsAnAgentAndRetriesIt(t *testing.T) {
	t.Parallel()
	facts := &phaseRestarter{}
	h := freshSessionHarness(t, facts)
	token := readyImplementer(t, h)

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer),
		http.StatusOK, AgentActionResponse{State: "queued", Claim: string(token)})
	if got := h.stored(token); got.State != supervise.StateQueued || got.Session != "ses_implementer" {
		t.Fatalf("the stopped agent's claim is %s on session %q, want it queued with its session kept", got.State, got.Session)
	}

	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleImplementer),
		http.StatusAccepted, AgentActionResponse{State: "queued", PhaseNotRestarted: string(token) + " stays queued, and the start of its phase implementing " +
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

func TestTheControllerStopsTheArchitectOfABacklogOrDoneRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
	}{
		{"parked in backlog", phase.Implementing, "backlog"},
		{"done", phase.Done, "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token, _ := h.launchIn("LEGION-208", "LEGION-208", claim.RoleArchitect)
			h.ready(token, "ses_architect", 1)
			h.recordIssue(record.Issue{
				Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
				Project: testProject, Title: "LEGION-208", Phase: tc.at, Generation: 1, Status: tc.status,
			})
			loc := h.stored(token).Locator
			if loc == nil {
				t.Fatalf("the root's architect records no process before the stop")
			}
			releases := len(h.runtime.CallsOf("Release"))

			wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-208", claim.RoleArchitect),
				http.StatusOK, AgentActionResponse{State: string(supervise.StateQueued), Claim: string(token)})

			if got := h.stored(token); got.State != supervise.StateQueued || got.Locator != nil || got.Session != "ses_architect" {
				t.Fatalf("the stopped root architect's claim is %s with process %+v on session %q, want it queued with no process and its session kept",
					got.State, got.Locator, got.Session)
			}
			calls := h.runtime.CallsOf("Release")
			if len(calls) != releases+1 || calls[len(calls)-1].Released.Claim != token || calls[len(calls)-1].Released.Locator == nil ||
				!reflect.DeepEqual(*calls[len(calls)-1].Released.Locator, *loc) {
				t.Fatalf("the runtime's releases after the stop are %+v, want one more, of %s's process %+v", calls[releases:], token, *loc)
			}
		})
	}
}

func TestTheControllersRetryRefusesAnAgentInATurn(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	token := workingImplementer(t, h)

	refusedSaying(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleImplementer),
		http.StatusConflict, claimInATurn,
		string(token)+" is stored working, and a retry reaches no agent in a turn. A retry reaches an agent that is queued or failed. "+wantAskAgainLater)
	m, _ := h.supervisor.Machine(token)
	if view := m.View(); view.State != supervise.StateWorking {
		t.Fatalf("after the refusal the claim is %s, want it working", view.State)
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
	{"compact", "/legion/v1/claims/compact", compactOp},
	{"fresh_session", "/legion/v1/claims/fresh-session", freshSessionOp},
	{"cancel_turn", cancelTurnPath, cancelTurnOp},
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
		"compact":       readyImplementer,
		"fresh_session": readyImplementer,
		"cancel_turn":   readyImplementer,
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
			if view := m.View(); view.State != before.State {
				t.Fatalf("the refused request left the claim %s, want it %s",
					view.State, before.State)
			}
			if got := len(h.runtime.Calls()); got != calls {
				t.Fatalf("the refused request reached the runtime: %v", h.runtime.Methods()[calls:])
			}
		})
	}
}

func TestOnlyAPersonStartsAnAgentThatTheDaemonHoldsForAPerson(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			token, _ := h.launchIn("LEGION-208", "LEGION-209", role)
			h.ready(token, "ses_held", 1)
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByDaemon, Hold: "its pod froze twice"}); err != nil {
				t.Fatal(err)
			}

			for _, route := range []string{"/legion/v1/agents/retry", "/legion/v1/claims/fresh-session"} {
				answer := askAgentAction(t, h, route, "LEGION-209", role)
				if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), "only a person starts it, with `legion claims retry --claim "+string(token)+"`") {
					t.Fatalf("the controller's %s = %d %s, want it refused with the command a person runs", route, answer.Code, answer.Body)
				}
				if got := h.stored(token); got.State != supervise.StateQueued || !got.HeldForAPerson() || got.Session != "ses_held" {
					t.Fatalf("after the controller's %s the claim is %s on session %q with the stop at row %d, want it held as before",
						route, got.State, got.Session, got.StoppedStartRow)
				}
			}

			answer := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
			if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
				t.Fatalf("a person's retry = %d %s, want it done", answer.Code, answer.Body)
			}
			if got := h.stored(token); got.HeldForAPerson() {
				t.Fatal("the agent is still held after a person's retry")
			}
		})
	}
}
