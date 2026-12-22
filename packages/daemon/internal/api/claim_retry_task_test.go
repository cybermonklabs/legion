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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// heldTaskSeed is what heldTasks seeds LEGION-209 with: the phase it stands in and its hold, the
// steps of its plan's tasks a, b and c, where c needs a and b and waits (heldTasks stamps each
// step with the issue and its generation), the step each of a and b runs at and whether a failed
// claim held it there or its owner stopped it there, and the agent of the issue's claim a retry
// reaches, with that claim's role.
type heldTaskSeed struct {
	phase   phase.Phase
	hold    *record.Hold
	steps   []record.PlanStep
	at      []heldTaskAt
	retried claim.Agent
	// role is the role of the retried agent's claim, the reviewer's where it names none.
	role claim.Role
}

// heldTaskAt is where a task of heldTaskSeed runs: the place of its step, and whether a failed
// claim held it there.
type heldTaskAt struct {
	task  string
	place int
	held  bool
	// stopped is whether its owner stopped it there instead, which ends the run of its step
	// (workflow's stopTask), so the claim of that step runs no open run.
	stopped bool
}

// retryHarness applies route facts through the real workflow engine and records them. It records
// the root of the held child seeded by seedHeldChild, at planning.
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

// seedHeldChild records the held child and its plan from seed, stamping its steps with the issue and
// generation: each of a and b stands where seed.at says, through the daemon's own writes
// (recordtest.PutPlan), and its step's run opened under the claim its start ran it on, which the
// stop of a stopped task ended. Both reviewer and implementer retries seed through it.
func seedHeldChild(t *testing.T, h *harness, seed heldTaskSeed) {
	t.Helper()
	const root, key = "LEGION-208", "LEGION-209"
	parent := root
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: seed.phase, Hold: seed.hold, Generation: 1, Status: "in_progress"}
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	for _, at := range seed.at {
		task := record.PlanTask{Issue: key, Generation: 1, Task: at.task, PlanVersion: 1, BlockText: "Task " + at.task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: at.place}}
		switch {
		case at.stopped:
			task.State, task.StoppedReason = record.TaskStopped, "task "+at.task+" of "+key+" was stopped by its owner"
		case at.held:
			task.State = record.TaskHeld
		}
		tasks = append(tasks, task)
	}
	tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting, Needs: []string{"a", "b"}})
	for i := range seed.steps {
		seed.steps[i].Issue, seed.steps[i].Generation = key, 1
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, seed.steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for _, at := range seed.at {
			row, _ := stored.TaskOf(at.task)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: at.place}
			step, _ := record.StepAt(stored.Steps[at.task], place)
			worker, err := record.StepRunClaim(testProject, key, claim.Role(step.Role), step, true)
			if err != nil {
				return err
			}
			run, err := records.StartRun(ctx, tx, row.ID, place, record.RunStart{Claim: worker, StartedAt: v.GivenAt,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: at.task, Step: at.place,
						Kind: record.PlaceStep, Role: step.Role, Agent: string(worker), Generation: 1, StartedAt: &v.GivenAt}
				}})
			if err != nil {
				return err
			}
			if at.stopped {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	// The issue is seeded over the plan's rows, which say where it stands (recordtest.SeedAt).
	h.recordIssue(issue)
}

// heldTasks registers the claim named by seed, of seed's role (the reviewer's where it names
// none), seeds the child and stops the claim through the operator route, leaving it retired for a
// retry.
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
	if got := h.stored(token).State; got != supervise.StateRetired {
		t.Fatalf("the stopped %s is %s, want retired", seed.retried, got)
	}
	return h, facts, token
}

// heldTasksOfTwoRoles is heldTasks of a plan whose tasks are a, `implementer`, b, `implementer
// reviewer`, and c, `tester`, which needs both. A failed claim held b at its reviewer's step; c
// waits. Where aRuns, a runs at its implementer's step, so the issue stands in implementing, a's
// phase, with no hold; otherwise a failed claim held a there too, so the issue stands held, from
// implementing, a's phase, which comes first. The retry reaches LEGION-209's reviewer's own claim.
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

// A retry of a claim whose role stands at no held step names no task: the child's owner stopped
// task a, `implementer`, at its implementer's step, which ended that step's run, and a failed
// claim held task b, `implementer reviewer`, at its reviewer's step, so no task runs and the issue
// stands held from implementing, a's phase, which comes first, for the stop (workflow's
// issuePhaseOfTasks). The operator's retry of the implementer's own claim reaches the retry of a
// held issue (intake.RetryOrEscalate), since the step the stop ended is the implementer's
// (worksPhase, record.Store.StoppedStep), and names no task in it: a stopped task is no held task a
// retry releases, and b, the one held task, stands at another role's step (heldTaskOfClaim). The
// workflow reads a retry that names no task as one of the one held task, b (workflow's heldScope),
// whose reviewer's step another claim works, and refuses it PHASE_NOT_RESTARTED (workflow's
// stepMovedRefusal), so a stays stopped and b held.
//
// The fault it catches is a retry's held task picked without its role (its control:
// heldTaskOfClaim without its test of the task's role, `task.Role != role`), under which the
// retry of the implementer's claim names task b, the plan's one held task, though b's step is the
// reviewer's.
func TestARetryOfAClaimWithNoHeldTaskOfItsRoleNamesNoTask(t *testing.T) {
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

// heldTasksOfOneRole is the retry harness (retryHarness) and a child of the harness's root,
// whose plan holds tasks a, `implementer`, under agent implementer, b, `implementer`, under agent
// implementer-2, and c, `tester`, which needs both and waits (seedHeldChild). A failed claim held b
// at its implementer's step. Where aRuns, a runs at its implementer's step, so the issue stands in
// implementing with no hold; otherwise a failed claim held a there too, so the issue stands held
// from implementing. Both implementer claims (implementer and implementer-2) are registered, ready,
// and stopped by the operator, so both are retired and a retry reaches either.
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

// A retry of a held claim retries the held task of its own agent: tasks a and b of the held child are
// both held at steps of one role, implementer, under two agents whose names differ (implementer
// and implementer-2). A retry of one agent's claim, through the operator's retry
// (`POST /legion/v1/operator/claims/{token}/retry`) or the controller's retry naming the claim
// (`POST /legion/v1/agents/retry`), names the task whose step that agent works in the retry it
// applies (intake.RetryOrEscalate.Task) and releases that task alone, leaving the other task held.
// Where task a runs and task b alone is held, the operator's retry of a's retired agent restarts
// a's phase (intake.RestartPhase) and leaves b held, rather than retrying b.
//
// The fault it catches is a held task chosen by the claim's role alone (its control: dropping the
// claim's own open run from heldTaskOfClaim in api's claimstart.go, the read of
// record.Store.RunOfClaim, so its one-held-task-of-the-role fallback decides; seedHeldChild starts
// a run on each task's step, so that lookup decides every case here. Two tasks held at one role
// then make the retry name no task, which the workflow refuses TASK_REQUIRED, and a retry of
// running task a's agent while b alone is held names b, whose step another claim works, which the
// workflow's stepMovedRefusal refuses PHASE_NOT_RESTARTED).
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

// The held task of a claim is read from the claim's own open run (record.Store.RunOfClaim), which
// the fixture keeps on each seeded task, never from the issue's running-step projection, which is
// cleared here and which record.HeldTasks does not read. Its control is dropping that run lookup
// from heldTaskOfClaim so the one-held-task-of-the-role fallback decides: the running task's claim
// then selects its sole held sibling, and two held tasks match neither claim.
func TestAHeldTaskLookupWithoutARunningStepMatchesTheClaimsAgent(t *testing.T) {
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
