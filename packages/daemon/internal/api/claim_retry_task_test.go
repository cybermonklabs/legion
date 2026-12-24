package api

import (
	"cmp"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type heldTaskSeed struct {
	phase   phase.Phase
	hold    *record.Hold
	steps   []record.PlanStep
	at      []heldTaskAt
	retried claim.Agent
	role    claim.Role
}

type heldTaskAt struct {
	task    string
	place   int
	held    bool
	stopped bool
}

func retryHarness(t *testing.T) (*harness, *factRecorder) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: steps, Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{engine, facts},
	}).Handler
	const root = "LEGION-208"
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})
	return h, facts
}

func seedHeldChild(t *testing.T, h *harness, seed heldTaskSeed) {
	t.Helper()
	const root, key = "LEGION-208", "LEGION-209"
	parent := root
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: seed.phase, Hold: seed.hold, Generation: 1, Status: "in_progress"}
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	for i := range seed.steps {
		seed.steps[i].Issue, seed.steps[i].Generation = key, 1
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, v, tasks, seed.steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for _, at := range seed.at {
			row, _ := stored.TaskOf(at.task)
			task := row.ID
			place := record.TaskPlace{Kind: record.PlaceStep, Position: at.place}
			if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
				return err
			}
			step, _ := record.StepAt(stored.Steps[at.task], place)
			worker, err := record.StepRunClaim(testProject, key, claim.Role(step.Role), step, true)
			if err != nil {
				return err
			}
			run, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: worker, StartedAt: v.GivenAt,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: at.task, Step: at.place,
						Kind: record.PlaceStep, Role: step.Role, Agent: string(worker), Generation: 1, StartedAt: &v.GivenAt}
				}})
			if err != nil {
				return err
			}
			if at.stopped {
				if err := records.StopTask(ctx, tx, task, "task "+at.task+" of "+key+" was stopped by its owner"); err != nil {
					return err
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				continue
			}
			if !at.held {
				continue
			}
			if err := records.HoldTask(ctx, tx, task, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	h.recordIssue(issue)
}

func heldTasks(t *testing.T, seed heldTaskSeed) (*harness, *factRecorder, claim.Token) {
	t.Helper()
	h, facts := retryHarness(t)
	const root, key = "LEGION-208", "LEGION-209"
	token, err := claim.AgentToken(testProject, key, seed.retried)
	if err != nil {
		t.Fatalf("token of %s: %v", seed.retried, err)
	}
	h.launchAs(root, key, cmp.Or(seed.role, claim.RoleReviewer), token)
	h.ready(token, "ses_"+string(seed.retried), 1)
	seedHeldChild(t, h, seed)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(token).State; got != supervise.StateQueued {
		t.Fatalf("the stopped %s is %s, want retired", seed.retried, got)
	}
	return h, facts, token
}

func heldTasksOfTwoRoles(t *testing.T, aRuns bool) (*harness, *factRecorder, claim.Token) {
	t.Helper()
	seed := heldTaskSeed{
		phase: phase.Held, hold: &record.Hold{From: phase.Implementing},
		steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
			{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		},
		at:      []heldTaskAt{{task: "a", place: 1, held: !aRuns}, {task: "b", place: 2, held: true}},
		retried: "reviewer",
	}
	if aRuns {
		seed.phase, seed.hold = phase.Implementing, nil
	}
	return heldTasks(t, seed)
}

func taskStates(t *testing.T, h *harness) map[string]record.PlanTask {
	t.Helper()
	got := map[string]record.PlanTask{}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, "LEGION-209", 1)
		if err != nil || stored == nil {
			return err
		}
		for _, task := range stored.Tasks {
			got[task.Task] = task
		}
		return nil
	}); err != nil {
		t.Fatalf("read the plan of LEGION-209: %v", err)
	}
	return got
}

func TestARetryOfAClaimRetriesTheHeldTaskOfItsRole(t *testing.T) {
	t.Parallel()
	controllersRetry := func(t *testing.T, h *harness, _ claim.Token) *httptest.ResponseRecorder {
		return askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleReviewer)
	}
	for _, route := range []struct {
		name  string
		aRuns bool
		ask   func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder
	}{
		{name: "the controller's retry", ask: controllersRetry},
		{name: "the operator's retry", ask: func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
		}},
		{name: "the controller's fresh session", ask: func(t *testing.T, h *harness, _ claim.Token) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleReviewer)}, nil)
		}},
		{name: "the controller's retry while another task runs", aRuns: true, ask: controllersRetry},
	} {
		t.Run(route.name, func(t *testing.T) {
			h, facts, token := heldTasksOfTwoRoles(t, route.aRuns)

			recorder := route.ask(t, h, token)
			if recorder.Code >= http.StatusMultipleChoices {
				t.Fatalf("%s of the reviewer's claim = %d, want it taken; body %s", route.name, recorder.Code, recorder.Body)
			}
			var retries []intake.RetryOrEscalate
			for _, fact := range facts.recorded() {
				if retry, ok := fact.(intake.RetryOrEscalate); ok {
					retries = append(retries, retry)
				}
			}
			if len(retries) != 1 || retries[0].Issue != "LEGION-209" || retries[0].Decision != intake.RetryDecision || retries[0].Task != "b" {
				t.Fatalf("%s applied the retries %+v, want one retry of LEGION-209 naming task b", route.name, retries)
			}
			tasks := taskStates(t, h)
			if b := tasks["b"]; b.State != record.TaskRunning || b.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
				t.Errorf("after %s task b is %s at %+v, want it running at its reviewer's step 2", route.name, b.State, b.Place)
			}
			wantA, words := record.TaskHeld, "still held"
			if route.aRuns {
				wantA, words = record.TaskRunning, "running on"
			}
			if a := tasks["a"]; a.State != wantA || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Errorf("after %s task a is %s at %+v, want it %s at its implementer's step 1", route.name, a.State, a.Place, words)
			}
		})
	}
}

func TestARetryOfAClaimWithNoHeldTaskOfItsRoleNamesNoTask(t *testing.T) {
	t.Parallel()
	h, facts, token := heldTasks(t, heldTaskSeed{
		phase: phase.Held, hold: &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped},
		steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
			{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		},
		at:      []heldTaskAt{{task: "a", place: 1, stopped: true}, {task: "b", place: 2, held: true}},
		retried: "implementer",
		role:    claim.RoleImplementer,
	})

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("the operator's retry = %d, want %d; body %s", recorder.Code, http.StatusConflict, recorder.Body)
	}
	var retries []intake.RetryOrEscalate
	for _, fact := range facts.recorded() {
		if retry, ok := fact.(intake.RetryOrEscalate); ok {
			retries = append(retries, retry)
		}
	}
	if len(retries) != 1 || retries[0].Issue != "LEGION-209" || retries[0].Decision != intake.RetryDecision || retries[0].Task != "" || retries[0].Claim != token {
		t.Fatalf("the operator's retry of the implementer's claim applied the retries %+v, want one retry of LEGION-209 naming no task and claim %s", retries, token)
	}
	tasks := taskStates(t, h)
	if a := tasks["a"]; a.State != record.TaskStopped || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Errorf("after the retry task a is %s at %+v, want it still stopped at its implementer's step 1", a.State, a.Place)
	}
	if b := tasks["b"]; b.State != record.TaskHeld || b.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
		t.Errorf("after the retry task b is %s at %+v, want it still held at its reviewer's step 2", b.State, b.Place)
	}
}

func heldTasksOfOneRole(t *testing.T, aRuns bool) (*harness, *factRecorder, claim.Token, claim.Token) {
	t.Helper()
	h, facts := retryHarness(t)
	const root, key = "LEGION-208", "LEGION-209"
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	retireAgent := func(agent claim.Agent) claim.Token {
		token, err := claim.AgentToken(testProject, key, agent)
		if err != nil {
			t.Fatalf("agent token for %s: %v", agent, err)
		}
		m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
			Token: token, Project: testProject, Tree: root, Issue: key, Role: claim.RoleImplementer, State: supervise.StateQueued,
		}, "role prompt")
		if err != nil {
			t.Fatalf("create %s: %v", token, err)
		}
		if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()}); err != nil {
			t.Fatalf("spawn %s: %v", token, err)
		}
		h.ready(token, "ses_"+string(agent), 1)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("stop %s = %d, want 200; body %s", token, recorder.Code, recorder.Body)
		}
		if got := h.stored(token).State; got != supervise.StateQueued {
			t.Fatalf("the stopped %s is %s, want retired", token, got)
		}
		return token
	}
	tokenA := retireAgent("implementer")
	tokenB := retireAgent("implementer-2")

	seed := heldTaskSeed{
		phase: phase.Held, hold: &record.Hold{From: phase.Implementing},
		steps: []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		},
		at: []heldTaskAt{{task: "a", place: 1, held: !aRuns}, {task: "b", place: 1, held: true}},
	}
	if aRuns {
		seed.phase, seed.hold = phase.Implementing, nil
	}
	seedHeldChild(t, h, seed)
	return h, facts, tokenA, tokenB
}

func TestARetryOfAClaimRetriesTheHeldTaskOfItsOwnAgent(t *testing.T) {
	t.Parallel()
	operatorRetry := func(_ *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	}
	controllerRetry := func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, "/legion/v1/agents/retry",
			ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer), Claim: string(token)}, nil)
	}
	for _, tc := range []struct {
		name    string
		aRuns   bool
		targetB bool
		ask     func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder
	}{
		{name: "the operator's retry of task a's agent implementer", ask: operatorRetry},
		{name: "the operator's retry of task b's agent implementer-2", targetB: true, ask: operatorRetry},
		{name: "the controller's retry of task a's agent implementer", ask: controllerRetry},
		{name: "the controller's retry of task b's agent implementer-2", targetB: true, ask: controllerRetry},
		{name: "the operator's retry of running task a's agent while b is held", aRuns: true, ask: operatorRetry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, tokenA, tokenB := heldTasksOfOneRole(t, tc.aRuns)
			target, wantTask, otherTask := tokenA, "a", "b"
			if tc.targetB {
				target, wantTask, otherTask = tokenB, "b", "a"
			}

			recorder := tc.ask(t, h, target)
			if recorder.Code >= http.StatusMultipleChoices {
				t.Fatalf("%s = %d, want it taken; body %s", tc.name, recorder.Code, recorder.Body)
			}
			if tc.aRuns {
				var restarts []intake.RestartPhase
				for _, fact := range facts.recorded() {
					if restart, ok := fact.(intake.RestartPhase); ok {
						restarts = append(restarts, restart)
					}
				}
				if len(restarts) != 1 || restarts[0].Issue != "LEGION-209" || restarts[0].Role != claim.RoleImplementer || restarts[0].Claim != target {
					t.Fatalf("%s applied the restarts %+v (all facts %+v), want one RestartPhase of LEGION-209 for %s", tc.name, restarts, facts.recorded(), target)
				}
			} else {
				var retries []intake.RetryOrEscalate
				for _, fact := range facts.recorded() {
					if retry, ok := fact.(intake.RetryOrEscalate); ok {
						retries = append(retries, retry)
					}
				}
				if len(retries) != 1 || retries[0].Issue != "LEGION-209" || retries[0].Decision != intake.RetryDecision || retries[0].Task != wantTask || retries[0].Claim != target {
					t.Fatalf("%s applied the retries %+v, want one retry of LEGION-209 naming task %s and claim %s", tc.name, retries, wantTask, target)
				}
			}
			tasks := taskStates(t, h)
			if got := tasks[wantTask]; got.State != record.TaskRunning || got.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Errorf("after %s task %s is %s at %+v, want it running at its implementer's step 1", tc.name, wantTask, got.State, got.Place)
			}
			if other := tasks[otherTask]; other.State != record.TaskHeld || other.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Errorf("after %s task %s is %s at %+v, want it still held at its implementer's step 1", tc.name, otherTask, other.State, other.Place)
			}
		})
	}
}

func TestAHeldTaskLookupWithoutARunningStepMatchesTheClaimsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		aHeld    bool
		agent    claim.Agent
		wantTask string
	}{
		{name: "the running task's claim does not select its held sibling", agent: "implementer"},
		{name: "the held task's claim selects that task", agent: "implementer-2", wantTask: "b"},
		{name: "two held tasks select the first claim's task", aHeld: true, agent: "implementer", wantTask: "a"},
		{name: "two held tasks select the second claim's task", aHeld: true, agent: "implementer-2", wantTask: "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := retryHarness(t)
			seed := heldTaskSeed{
				phase: phase.Implementing,
				steps: []record.PlanStep{
					{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
					{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
				},
				at: []heldTaskAt{{task: "a", place: 1, held: tc.aHeld}, {task: "b", place: 1, held: true}},
			}
			if tc.aHeld {
				seed.phase, seed.hold = phase.Held, &record.Hold{From: phase.Implementing}
			}
			seedHeldChild(t, h, seed)
			s := &server{pool: h.store.Pool(), records: record.NewStore()}
			recorded, err := s.recordedIssue(h.ctx, "LEGION-209")
			if err != nil || recorded == nil {
				t.Fatalf("read the child: %+v, %v", recorded, err)
			}
			recorded.Running = nil
			token, err := claim.AgentToken(testProject, recorded.Key, tc.agent)
			if err != nil {
				t.Fatal(err)
			}
			got, ok, err := s.heldTaskOfClaim(h.ctx, recorded, claim.RoleImplementer, token)
			if err != nil || ok != (tc.wantTask != "") || got.Task != tc.wantTask {
				t.Fatalf("held task of %s = %+v, %t, %v; want task %q", token, got, ok, err, tc.wantTask)
			}
		})
	}
}
