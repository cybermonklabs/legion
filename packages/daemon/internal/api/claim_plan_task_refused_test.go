package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// readyPlanAgent is the claim of agent on the child implementersOfTwoTasks records, a worker of
// the implementer's role in its tree, launched and ready.
func readyPlanAgent(t *testing.T, h *harness, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken(testProject, "LEGION-209", agent)
	if err != nil {
		t.Fatalf("agent token for %s: %v", agent, err)
	}
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "role prompt")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	h.ready(token, "ses_"+string(agent), 1)
	return token
}

// A request by role of an issue of several tasks that names a plan task the plan cannot answer for
// is refused, and reaches no agent: on the issue, whose tasks a and b each run a step of the
// implementer under agents of their own (impl-a and impl-b, both ready) and whose implementer's
// phases row last named impl-a's claim (implementersOfTwoTasks), a `planTask` that is no task of
// the plan (bb, a misspelling of b) and a `planTask` that is a task of the plan with no step of the
// implementer (c, the tester's) are each refused 409 PLAN_TASK_NOT_OF_ROLE at every action of the
// agent door (stop, retry, suspend, resume, fresh session, compact), with a `claim` named and
// without, and at the operator's spawn, naming the plan's tasks or the tasks that have a step of
// the implementer. Each refusal launches nothing and leaves both claims as they were, impl-a's
// among them, which the role's row names.
//
// The fault it catches is an invalid explicit selector reaching another task's worker. The
// control is workerToken replacing its explicit-task branch with OpenRuns, the role's first open run and
// record.RunWorker, propagating the read error but skipping planTaskOfRole and ambiguity
// selection. The first implementer run is impl-a's, so an unclaimed invalid request reaches it
// instead of being refused, and a named request is judged against that wrong selection.
func TestAPlanTaskThatStandsForNoStepOfTheRoleIsRefused(t *testing.T) {
	const key = "LEGION-209"
	for _, tc := range []struct {
		name     string
		planTask string
		want     string
	}{
		{
			name:     "a planTask the plan does not hold",
			planTask: "bb",
			want:     "planTask bb is no task of the plan of LEGION-209, whose tasks are a, b, c: name one of them with planTask",
		},
		{
			name:     "a task of the plan with no step of the implementer",
			planTask: "c",
			want:     "planTask c of LEGION-209 has no step of the implementer; the tasks with one are a, b: name one of them with planTask",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := retryHarness(t)
			implementersOfTwoTasks(t, h, true)
			implA := readyPlanAgent(t, h, "impl-a")
			implB := readyPlanAgent(t, h, "impl-b")
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implA,
					StepTask: "a", StepPlace: 1})
			}); err != nil {
				t.Fatalf("seed the implementer's row of %s: %v", key, err)
			}
			before := map[claim.Token]supervise.Claim{implA: h.stored(implA), implB: h.stored(implB)}
			launches := len(h.runtime.Calls())

			for _, route := range []string{
				"/legion/v1/agents/stop", "/legion/v1/agents/retry", "/legion/v1/agents/suspend", "/legion/v1/agents/resume",
				"/legion/v1/claims/fresh-session", "/legion/v1/claims/compact",
			} {
				for _, named := range []claim.Token{"", implB} {
					recorder := h.request(http.MethodPost, route, ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: key,
						Role: string(claim.RoleImplementer), Claim: string(named), PlanTask: tc.planTask}, nil)
					refusedSaying(t, recorder, http.StatusConflict, "PLAN_TASK_NOT_OF_ROLE", tc.want)
				}
			}
			wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims", SpawnRequest{Tree: "LEGION-208", Issue: key,
				Role: claim.RoleImplementer, Prompt: "role prompt", PlanTask: tc.planTask}), http.StatusConflict,
				"spawn refused: "+tc.want+". This request launched no agent and sent no task.")

			for token, was := range before {
				if got := h.stored(token); got.State != was.State || got.Session != was.Session {
					t.Errorf("after the refusals %s is %s in session %q, want %s in %q as it was", token, got.State, got.Session, was.State, was.Session)
				}
			}
			if got := len(h.runtime.Calls()); got != launches {
				t.Errorf("the refusals made %d runtime calls, want none", got-launches)
			}
		})
	}
}

func TestAgentActionsRefuseAnAmbiguousRoleAndNameTheClaims(t *testing.T) {
	for _, action := range agentDoorActions {
		t.Run(action.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			implementersOfTwoTasks(t, h, false)
			first := readyPlanAgent(t, h, "implementer")
			second := readyPlanAgent(t, h, "impl-b")
			recorder := askAgentAction(t, h, action.route, "LEGION-209", claim.RoleImplementer)
			if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), string(first)) ||
				!strings.Contains(recorder.Body.String(), string(second)) {
				t.Fatalf("%s by role = %d %s, want 409 naming both claims", action.name, recorder.Code, recorder.Body)
			}
			for _, token := range []claim.Token{first, second} {
				if got := h.stored(token).State; got != supervise.StateReady {
					t.Errorf("%s changed to %s, want ready", token, got)
				}
			}
		})
	}
}

func TestControllerStopNamesTheStoppedClaim(t *testing.T) {
	for _, multiple := range []bool{false, true} {
		name := "one claim by role"
		if multiple {
			name = "two claims by token"
		}
		t.Run(name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			implementersOfTwoTasks(t, h, false)
			token := readyPlanAgent(t, h, "impl-b")
			req := ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}
			if multiple {
				readyPlanAgent(t, h, "implementer")
				req.Claim = string(token)
			}
			recorder := h.request(http.MethodPost, "/legion/v1/agents/stop", req, nil)
			if recorder.Code != http.StatusOK {
				t.Fatalf("stop = %d %s, want 200", recorder.Code, recorder.Body)
			}
			var answer map[string]any
			decodeInto(t, recorder, &answer)
			if answer["claim"] != string(token) || answer["state"] != "retired" {
				t.Fatalf("stop answer = %v, want claim %s retired", answer, token)
			}
		})
	}
}

func TestControllerStopByClaimAlone(t *testing.T) {
	const tree, issue = "LEGION-208", "LEGION-209"
	h := freshSessionHarness(t, &phaseRestarter{})
	implementersOfTwoTasks(t, h, true)
	sibling := readyPlanAgent(t, h, "impl-a")
	selected := readyPlanAgent(t, h, "impl-b")

	unknown, err := claim.AgentToken(testProject, issue, "impl-unknown")
	if err != nil {
		t.Fatal(err)
	}
	// The foreign claim shares the selected worker's issue and agent name. The harness
	// can resolve its machine, so the request must not act on it or substitute the local token.
	const outside = "outside"
	foreign, err := claim.AgentToken(outside, issue, "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, outside, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the foreign tree: %v", err)
	}
	_, release, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: foreign, Project: outside, Tree: tree, Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}, "role prompt")
	if err != nil {
		t.Fatalf("create the foreign claim: %v", err)
	}
	release()

	stop := func(t *testing.T, token claim.Token) *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/agents/stop", map[string]string{
			"grantId": controllerGrant(t, h).GrantID,
			"claim":   string(token),
		}, nil)
	}
	before := map[claim.Token]supervise.Claim{
		sibling: h.stored(sibling), selected: h.stored(selected), foreign: h.stored(foreign),
	}
	for _, token := range []claim.Token{sibling, selected} {
		if c := before[token]; c.State != supervise.StateReady || c.Locator == nil {
			t.Fatalf("claim %s starts in %s with locator %v, want ready with a live process", token, c.State, c.Locator)
		}
	}
	for _, tc := range []struct {
		name  string
		token claim.Token
	}{
		{"unknown", unknown},
		{"foreign", foreign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := len(h.runtime.Calls())
			refused(t, stop(t, tc.token), http.StatusNotFound, "NO_CLAIM")
			for token, was := range before {
				if got := h.stored(token); !reflect.DeepEqual(got, was) {
					t.Errorf("refusal changed claim %s: before %+v, after %+v", token, was, got)
				}
			}
			if got := len(h.runtime.Calls()); got != calls {
				t.Errorf("the refused stop made %d runtime calls, want none", got-calls)
			}
		})
	}
	t.Run("selected worker", func(t *testing.T) {
		// Stopping a named claim needs its claim record, not the workflow's step records.
		h.handler = NewServer("127.0.0.1", 8437, Options{
			Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
			OperatorToken: testOperatorToken, Controller: h.store, Releaser: h.runtime, Trees: h.store,
		}).Handler
		releases := len(h.runtime.CallsOf("Release"))
		wantAgentActionAnswer(t, stop(t, selected), http.StatusOK, AgentActionResponse{
			Claim: string(selected), State: "retired",
		})
		if got := h.stored(selected); got.State != supervise.StateRetired || got.Locator != nil {
			t.Errorf("selected claim %s is %s with locator %v, want retired with no process", selected, got.State, got.Locator)
		}
		if got := h.stored(sibling); !reflect.DeepEqual(got, before[sibling]) {
			t.Errorf("stop changed sibling claim %s: before %+v, after %+v", sibling, before[sibling], got)
		}
		if got := h.runtime.CallsOf("Release")[releases:]; len(got) != 1 || got[0].Released.Claim != selected ||
			!reflect.DeepEqual(got[0].Released.Locator, before[selected].Locator) {
			t.Errorf("stop released %+v, want only claim %s at %v", got, selected, before[selected].Locator)
		}
	})
}

func TestOperatorSpawnRefusesAnAmbiguousRole(t *testing.T) {
	h := freshSessionHarness(t, &phaseRestarter{})
	implementersOfTwoTasks(t, h, false)
	first := readyPlanAgent(t, h, "implementer")
	second := readyPlanAgent(t, h, "impl-b")
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", SpawnRequest{
		Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "role prompt",
	})
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), string(first)) ||
		!strings.Contains(recorder.Body.String(), string(second)) {
		t.Fatalf("spawn by role = %d %s, want 409 naming both claims", recorder.Code, recorder.Body)
	}
	want := "spawn refused: role implementer of LEGION-209 has claims " + string(second) + ", " + string(first) +
		"; name the task with planTask, or act on one claim with `legion claims retry --claim <token>`. " +
		"This request launched no agent and sent no task."
	var answer map[string]any
	decodeInto(t, recorder, &answer)
	if len(answer) != 1 || answer["error"] != want {
		t.Fatalf("spawn refusal = %v, want only error %q", answer, want)
	}
	for _, token := range []claim.Token{first, second} {
		if got := h.stored(token).State; got != supervise.StateReady {
			t.Errorf("%s changed to %s, want ready", token, got)
		}
	}
}

func TestSpawnNamingAPlanTaskSelectsItsClaimAmongSameRole(t *testing.T) {
	implB, err := claim.AgentToken(testProject, "LEGION-209", "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	h, _ := retryHarness(t)
	implementersOfTwoTasks(t, h, true)
	readyPlanAgent(t, h, "impl-a")
	readyPlanAgent(t, h, "implementer")
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", SpawnRequest{
		Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer,
		Prompt: "role prompt", PlanTask: "b",
	})
	if recorder.Code != http.StatusCreated {
		t.Fatalf("spawn naming task b beside two live implementer claims = %d %s, want 201", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	decodeInto(t, recorder, &got)
	if got.Token != implB {
		t.Fatalf("spawn naming task b launched %s, want %s", got.Token, implB)
	}
}

func TestStopNamingAPlanTaskSelectsItsClaimAmongSameRole(t *testing.T) {
	h := freshSessionHarness(t, &phaseRestarter{})
	implementersOfTwoTasks(t, h, true)
	a := readyPlanAgent(t, h, "impl-a")
	b := readyPlanAgent(t, h, "impl-b")
	recorder := h.request(http.MethodPost, "/legion/v1/agents/stop", ClaimRequest{
		GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209",
		Role: string(claim.RoleImplementer), PlanTask: "b",
	}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("stop naming task b beside two live implementer claims = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := h.stored(b).State; got != supervise.StateRetired {
		t.Fatalf("impl-b is %s, want retired", got)
	}
	if got := h.stored(a).State; got != supervise.StateReady {
		t.Fatalf("impl-a is %s, want ready", got)
	}
}
