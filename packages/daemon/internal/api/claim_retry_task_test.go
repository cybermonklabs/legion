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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// heldTaskSeed is what heldTasks seeds LEGION-209 with: the phase it stands in and its hold, the
// steps of its plan's tasks a, b and c, where c needs a and b and waits (heldTasks stamps each
// step with the issue and its generation), the step each of a and b runs at and whether a failed
// claim held it there, and the agent of LEGION-209's reviewer claim a retry reaches.
type heldTaskSeed struct {
	phase   phase.Phase
	hold    *record.Hold
	steps   []record.PlanStep
	at      []heldTaskAt
	retried claim.Agent
}

// heldTaskAt is where a task of heldTaskSeed runs: the place of its step, and whether a failed
// claim held it there.
type heldTaskAt struct {
	task  string
	place int
	held  bool
}

// heldTasks is the harness with the daemon's own workflow engine applying the routes' facts,
// beside a recorder of them, and LEGION-209, a child of LEGION-208, as seed gives it. The plan,
// which can hold two running tasks, is stored directly, past the validator (plan.Supported). The
// reviewer claim of seed.retried is registered, ready, and then stopped by the operator, so it is
// retired and a retry reaches it; heldTasks answers that claim's token.
func heldTasks(t *testing.T, seed heldTaskSeed) (*harness, *factRecorder, claim.Token) {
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
	token, err := claim.AgentToken(testProject, key, seed.retried)
	if err != nil {
		t.Fatalf("token of %s: %v", seed.retried, err)
	}
	h.launchAs(root, key, claim.RoleReviewer, token)
	h.ready(token, "ses_"+string(seed.retried), 1)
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
			task := storedTaskID(t, tx, records, key, 1, at.task)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: at.place}
			if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
				return err
			}
			step, _ := record.StepAt(stored.Steps[at.task], place)
			worker, err := record.StepRunClaim(testProject, key, claim.Role(step.Role), step, true)
			if err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: worker, StartedAt: v.GivenAt,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: at.task, Step: at.place,
						Kind: record.PlaceStep, Role: step.Role, Agent: string(worker), Generation: 1, StartedAt: &v.GivenAt}
				}}); err != nil {
				return err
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
	// The issue is seeded over the plan's rows, which say where it stands (recordtest.SeedAt).
	h.recordIssue(issue)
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
