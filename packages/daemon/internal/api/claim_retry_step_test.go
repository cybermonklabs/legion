package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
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

// heldReviewerSteps is the harness with the daemon's own workflow engine applying the routes'
// facts, beside a recorder of them, and LEGION-209, a child of LEGION-208, whose plan holds tasks a
// and b, `implementer reviewer` each, both at their reviewer's step, a's run by the reviewer's own
// claim and b's by reviewer-2's (record.PlanStep.RunsAsAgent), and c, which needs both, waiting. A
// failed claim held b at its reviewer's step; where aHeld, one held a there too, so the issue stands
// held from reviewing, and otherwise a runs, so the issue stands in reviewing. The plan of two
// running tasks is stored directly, past the validator (plan.Supported). retried, the agent of one
// of the two reviewer claims, is registered, ready and then stopped by the operator, so it is retired
// and a retry reaches it; it answers that claim's token.
func heldReviewerSteps(t *testing.T, aHeld bool, retried claim.Agent) (*harness, *factRecorder, claim.Token) {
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
	token, err := claim.AgentToken(testProject, key, retried)
	if err != nil {
		t.Fatalf("token of %s: %v", retried, err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	m, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: root, Issue: key, Role: claim.RoleReviewer, State: supervise.StateQueued,
	}, "role prompt")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	h.ready(token, "ses_"+string(retried), 1)
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: phase.Reviewing, Generation: 1, Status: "in_progress"}
	if aHeld {
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Reviewing}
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
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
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
		}{{"a", aHeld}, {"b", true}} {
			if err := records.MoveTask(ctx, tx, key, 1, at.task, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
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
		t.Fatalf("the stopped %s is %s, want retired", retried, got)
	}
	return h, facts, token
}

// A retry of a claim retries the held task of the step that claim runs (record.Issue.StepOfClaimAgent,
// by the rule record.RunningStep states), not the held task of its role: tasks a and b of LEGION-209
// each stand at a reviewer step, a's on the reviewer's own claim and b's on reviewer-2's
// (heldReviewerSteps). With b held and a running, the operator's retry of the reviewer's own claim
// names no held task: its step, a's, runs, so it restarts the phase (intake.RestartPhase), and b
// stays held. With both held, the retry of reviewer-2 names task b, the held task of its step, and
// the workflow releases b alone.
//
// The fault it catches is a retry's held task picked by role (its control: heldTaskOfClaim without
// its read of the claim's step, which names a role's one held task and none of two), under which
// the retry of the reviewer's own claim names b and the workflow refuses it PHASE_NOT_RESTARTED,
// since reviewer-2 works b's step, and the retry of reviewer-2 names no task while two are held and
// is refused TASK_REQUIRED.
func TestARetryOfAClaimRetriesTheHeldTaskOfItsStep(t *testing.T) {
	retry := func(t *testing.T, aHeld bool, retried claim.Agent) (int, string, []intake.Fact, map[string]record.PlanTask) {
		t.Helper()
		h, facts, token := heldReviewerSteps(t, aHeld, retried)
		recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
		return recorder.Code, recorder.Body.String(), facts.recorded(), taskStates(t, h)
	}
	t.Run("the retry of a running step's claim while another task's step of its role is held", func(t *testing.T) {
		code, body, applied, tasks := retry(t, false, "reviewer")
		if code >= http.StatusMultipleChoices {
			t.Fatalf("the retry of the reviewer's own claim = %d, want it taken: its step, a's, runs; body %s", code, body)
		}
		for _, fact := range applied {
			if retried, ok := fact.(intake.RetryOrEscalate); ok {
				t.Fatalf("the retry of the reviewer's own claim applied %+v, want no retry of a held task: its step, a's, runs", retried)
			}
		}
		if b := tasks["b"]; b.State != record.TaskHeld {
			t.Fatalf("after the retry of the reviewer's own claim task b is %s, want it still held", b.State)
		}
	})
	t.Run("the retry of a held step's claim while two steps of its role are held", func(t *testing.T) {
		code, body, applied, tasks := retry(t, true, "reviewer-2")
		if code >= http.StatusMultipleChoices {
			t.Fatalf("the retry of reviewer-2 = %d, want it taken; body %s", code, body)
		}
		var retries []intake.RetryOrEscalate
		for _, fact := range applied {
			if retried, ok := fact.(intake.RetryOrEscalate); ok {
				retries = append(retries, retried)
			}
		}
		if len(retries) != 1 || retries[0].Task != "b" {
			t.Fatalf("the retry of reviewer-2 applied the retries %+v, want one naming task b, the held task of its step", retries)
		}
		if a, b := tasks["a"], tasks["b"]; a.State != record.TaskHeld || b.State != record.TaskRunning {
			t.Fatalf("after the retry of reviewer-2 task a is %s and b %s, want a still held and b running", a.State, b.State)
		}
	})
}
