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
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// heldTaskSeed describes the child plan and the claim to retry.
type heldTaskSeed struct {
	phase   phase.Phase
	hold    *record.Hold
	steps   []record.PlanStep
	at      []heldTaskAt
	retried claim.Agent
	// role is the role of the retried agent's claim, the reviewer's where it names none.
	role claim.Role
}

// heldTaskAt describes where a task stands.
type heldTaskAt struct {
	task  string
	place int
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
// generation. It shares the task, stop and hold writes used by both reviewer and implementer
// retries.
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
				if err := records.StopTask(ctx, tx, task, "task "+at.task+" of "+key+" was stopped by its owner", record.StopOwner); err != nil {
					return err
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				continue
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

// Each retry route restarts the requested claim's running step without holding either task. Both
// tasks stand at a reviewer step, so the issue stands in reviewing, the phase the retried
// reviewer works (worksPhase); the retried claim is b's, which the controller names by its task.
func TestRetryRoutesRestartTheRequestedRunningTask(t *testing.T) {
	for _, route := range []struct {
		name  string
		fresh bool
		ask   func(*testing.T, *harness, claim.Token) *httptest.ResponseRecorder
	}{
		{"controller retry", false, func(t *testing.T, h *harness, _ claim.Token) *httptest.ResponseRecorder {
			// The controller's plain retry restarts the phase only where the issue holds its slot
			// (TestTheControllersRetryWhoseStartWaitsForASlotNamesTheWait).
			slotOf(t, h, "LEGION-209")
			return h.request(http.MethodPost, "/legion/v1/agents/retry",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleReviewer), PlanTask: "b"}, nil)
		}},
		{"operator retry", false, func(_ *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
		}},
		{"controller fresh session", true, func(t *testing.T, h *harness, _ claim.Token) *httptest.ResponseRecorder {
			return h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleReviewer), PlanTask: "b"}, nil)
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			h, facts, token := heldTasks(t, heldTaskSeed{
				phase: phase.Reviewing,
				steps: []record.PlanStep{
					{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
					{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
					{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
					{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
				},
				at: []heldTaskAt{{task: "a", place: 2}, {task: "b", place: 2}}, retried: "reviewer",
			})
			response := route.ask(t, h, token)
			if response.Code >= http.StatusMultipleChoices {
				t.Fatalf("%s = %d: %s", route.name, response.Code, response.Body)
			}
			var restarts []intake.RestartPhase
			for _, fact := range facts.recorded() {
				if restart, ok := fact.(intake.RestartPhase); ok {
					restarts = append(restarts, restart)
				}
			}
			if len(restarts) != 1 || restarts[0].Issue != "LEGION-209" || restarts[0].Role != claim.RoleReviewer ||
				restarts[0].Claim != token || restarts[0].FreshSession != route.fresh {
				t.Fatalf("%s applied %+v, want one reviewer restart naming %s, fresh=%t", route.name, restarts, token, route.fresh)
			}
			tasks := taskStates(t, h)
			for _, id := range []string{"a", "b"} {
				if tasks[id].State != record.TaskRunning {
					t.Errorf("task %s after %s = %+v, want running", id, route.name, tasks[id])
				}
			}
		})
	}
}
