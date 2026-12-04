package api

import (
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
)

// heldTasksOfTwoRoles is the harness with the daemon's own workflow engine applying the routes'
// facts, beside a recorder of them, and LEGION-209, a child of LEGION-208, whose plan holds tasks
// a, `implementer`, b, `implementer reviewer`, and c, `tester`, which needs both. A failed claim
// held b at its reviewer's step; c waits. Where aRuns, a runs at its implementer's step, so the
// issue stands in implementing, a's phase, with no hold; otherwise a failed claim held a there too,
// so the issue stands held, from implementing, a's phase, which comes first. LEGION-209's reviewer
// is registered, ready, and then stopped by the operator, so it is retired and a retry reaches it.
func heldTasksOfTwoRoles(t *testing.T, aRuns bool) (*harness, *factRecorder, claim.Token) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: steps, Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{engine, facts},
	}).Handler

	const root, key = "LEGION-208", "LEGION-209"
	parent := root
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})
	token, _ := h.launchIn(root, key, claim.RoleReviewer)
	h.ready(token, "ses_reviewer", 1)
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Generation: 1, Status: "in_progress"}
	if aRuns {
		issue.Phase, issue.Hold = phase.Implementing, nil
	}
	h.recordIssue(issue)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	planSteps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, v, tasks, planSteps); err != nil {
			return err
		}
		for _, at := range []struct {
			task  string
			place int
			held  bool
		}{{"a", 1, !aRuns}, {"b", 2, true}} {
			if err := records.MoveTask(ctx, tx, key, 1, at.task, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
				return err
			}
			if !at.held {
				continue
			}
			if err := records.HoldTask(ctx, tx, key, 1, at.task, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := h.stored(token).State; got != supervise.StateRetired {
		t.Fatalf("the stopped reviewer is %s, want retired", got)
	}
	return h, facts, token
}

// taskStates is each task of LEGION-209's plan as the store holds it now: its state and its place.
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

// A retry of a held claim retries the held task of its role: tasks a and b of LEGION-209 are
// held, a at its implementer's step and b at its reviewer's, so the issue stands held from
// implementing, and a retry of the reviewer's claim through each of the three routes that reach
// it - the controller's retry (`POST /legion/v1/agents/retry`), the operator's
// (`POST /legion/v1/operator/claims/{token}/retry`) and the controller's fresh session
// (`POST /legion/v1/claims/fresh-session`) - names task b in the retry it applies
// (intake.RetryOrEscalate.Task). The workflow releases b alone: b runs at its reviewer's step,
// and a stays held at its implementer's. With a running at its implementer's step instead, so the
// issue itself stands in implementing with no hold, the controller's retry of the reviewer's claim
// retries b the same way, and a runs on.
//
// The fault it catches is the retry of a claim naming no task while two tasks are held, which the
// workflow refuses TASK_REQUIRED, telling the caller to name a task that none of the three routes
// takes (its control: restartWorkedPhase's retry naming no task, under which b stays held), and
// the retry of a held task's claim read only where its issue stands held, which relaunches the
// claim with no phase start while another task runs (its control: restartWorkedPhase reading the
// held task only for an issue that stands held, under which that case applies no retry).
func TestARetryOfAClaimRetriesTheHeldTaskOfItsRole(t *testing.T) {
	controllersRetry := func(t *testing.T, h *harness, _ claim.Token) *httptest.ResponseRecorder {
		return askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleReviewer)
	}
	for _, route := range []struct {
		name string
		// aRuns is whether task a runs, so the issue stands in a's phase rather than held.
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

// heldTasksOfOneRole is the harness with the daemon's own workflow engine applying the routes'
// facts, beside a recorder of them, and LEGION-209, a child of LEGION-208, whose plan holds tasks
// a, `implementer`, under agent implementer, b, `implementer`, under agent implementer-2, and c,
// `tester`, which needs both and waits. A failed claim held b at its implementer's step. Where
// aRuns, a runs at its implementer's step, so the issue stands in implementing with no hold;
// otherwise a failed claim held a there too, so the issue stands held from implementing. Both
// implementer claims (implementer and implementer-2) are registered, ready, and stopped by the
// operator, so both are retired and a retry reaches either.
func heldTasksOfOneRole(t *testing.T, aRuns bool) (*harness, *factRecorder, claim.Token, claim.Token) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: steps, Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{engine, facts},
	}).Handler

	const root, key = "LEGION-208", "LEGION-209"
	parent := root
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	retireAgent := func(agent claim.Agent) claim.Token {
		token, err := claim.AgentToken(testProject, key, agent)
		if err != nil {
			t.Fatalf("agent token for %s: %v", agent, err)
		}
		m, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
			Token: token, Project: testProject, Tree: root, Issue: key, Role: claim.RoleImplementer, State: supervise.StateQueued,
		}, "role prompt")
		if err != nil {
			t.Fatalf("create %s: %v", token, err)
		}
		if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatalf("spawn %s: %v", token, err)
		}
		h.ready(token, "ses_"+string(agent), 1)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("stop %s = %d, want 200; body %s", token, recorder.Code, recorder.Body)
		}
		if got := h.stored(token).State; got != supervise.StateRetired {
			t.Fatalf("the stopped %s is %s, want retired", token, got)
		}
		return token
	}
	tokenA := retireAgent("implementer")
	tokenB := retireAgent("implementer-2")

	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing}, Generation: 1, Status: "in_progress"}
	if aRuns {
		issue.Phase, issue.Hold = phase.Implementing, nil
	}
	h.recordIssue(issue)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	planSteps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, v, tasks, planSteps); err != nil {
			return err
		}
		for _, at := range []struct {
			task string
			held bool
		}{{"a", !aRuns}, {"b", true}} {
			if err := records.MoveTask(ctx, tx, key, 1, at.task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
			if !at.held {
				continue
			}
			if err := records.HoldTask(ctx, tx, key, 1, at.task, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	return h, facts, tokenA, tokenB
}

// A retry of a held claim retries the held task of its own agent: tasks a and b of LEGION-209 are
// both held at steps of one role, implementer, under two agents whose names differ (implementer
// and implementer-2). A retry of one agent's claim, through the operator's retry
// (`POST /legion/v1/operator/claims/{token}/retry`) or the controller's retry naming the claim
// (`POST /legion/v1/agents/retry`), names the task whose step that agent works in the retry it
// applies (intake.RetryOrEscalate.Task) and releases that task alone, leaving the other task held.
// Where task a runs and task b alone is held, the operator's retry of a's retired agent restarts
// a's phase (intake.RestartPhase) and leaves b held, rather than retrying b.
//
// The fault it catches is a held task chosen by the claim's role alone (its control: the filter of
// the held tasks of a role in api's claimstart.go, `task.Role == role`, without the claim's agent,
// as P5 chooses, under which two tasks held at one role make the retry name no task, which the
// workflow refuses TASK_REQUIRED, and a retry of running task a's agent while b alone is held names
// b, whose step another agent works, which the workflow refuses PHASE_NOT_RESTARTED).
func TestARetryOfAClaimRetriesTheHeldTaskOfItsOwnAgent(t *testing.T) {
	operatorRetry := func(_ *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	}
	controllerRetry := func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, "/legion/v1/agents/retry",
			ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer), Claim: string(token)}, nil)
	}
	for _, tc := range []struct {
		name string
		// aRuns is whether task a runs while task b alone is held.
		aRuns bool
		// targetB selects task b's agent implementer-2 rather than task a's agent implementer.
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
