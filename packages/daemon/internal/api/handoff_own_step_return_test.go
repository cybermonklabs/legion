package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A failure reported at a step with no earlier implementation step returns the task to that same
// step, one pass on, as the workflow core decides. The core's entry into the place clears the
// place's rows, among them the row of the report the return carries, in the same apply that then
// starts the step again with that report; the carrier reads the report from the row the entry
// cleared. Task a tests joined implementation work and stands at step 2 with a pull request open.
// Task z also runs next. Replaying the report must not return a twice.
// Reading the report only after the entry clears its row would refuse the valid completion.
func TestAFailAtAStepWithNoEarlierImplementationStepReturnsTheTaskToItOnce(t *testing.T) {
	const key = "LEGION-208"
	roles := plan.BuiltinRoles()
	roles["other"] = plan.RoleDef{Name: "other", Type: plan.TypeTesting}
	roles["next"] = plan.RoleDef{Name: "next", Type: plan.TypeTesting}
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Deployment: plan.Deployment{Roles: roles}})
	ctx := t.Context()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", Needs: []string{"input"}, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
			{Issue: key, Generation: 1, Task: "input", PlanVersion: 1, BlockText: "Implement the input.",
				State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", Needs: []string{"a", "z"}, State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "other", Type: plan.TypeTesting, Agent: "other"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "next", Type: plan.TypeTesting, Agent: "next"},
			{Issue: key, Generation: 1, Task: "input", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "other", Type: plan.TypeTesting, Agent: "other"},
			{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "next", Type: plan.TypeTesting, Agent: "next-2"},
		}
		return putReportPlacePlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Step)
	reporter := newLiveClaim(t, h, key, "next")
	zToken, err := claim.AgentToken(testProject, key, "next-2")
	if err != nil {
		t.Fatal(err)
	}
	zWorker := liveClaimOnRole(t, h, key, zToken, "next")
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, okA := stored.TaskOf("a")
		z, okZ := stored.TaskOf("z")
		if !okA || !okZ {
			return fmt.Errorf("the plan holds a %t, z %t", okA, okZ)
		}
		branch, err := records.AssignTaskBranch(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: branch, HeadSHA: headSHA, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		started := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
		start := func(task record.TaskID, id string, place int, role claim.Role, token claim.Token, entry int64) error {
			started = started.Add(time.Minute)
			when := started
			_, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.RunStart{
				Claim: token, StartedAt: when, Entry: record.RunEntry{Entry: entry, Task: fmt.Sprintf("Run step %d of task %s.", place, id)},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: id, Step: place,
						Kind: record.PlaceStep, Role: string(role), Type: string(plan.TypeTesting), Agent: string(token), Generation: 1, StartedAt: &when}
				},
			})
			return err
		}
		if err := start(a.ID, "a", 2, "next", reporter.token, 1); err != nil {
			return err
		}
		return start(z.ID, "z", 1, "next", zWorker.token, 2)
	}); err != nil {
		t.Fatalf("seed the runs of %s: %v", key, err)
	}
	reporter.worksTask(t, supervise.RequestDeliver{ID: "outbox:next-a", Task: "Run step 2 of task a.", Phase: phase.Step,
		Generation: 1, Entry: 1, Role: "next", PlanTask: "a"})
	zWorker.worksTask(t, supervise.RequestDeliver{ID: "outbox:next-z", Task: "Run step 1 of task z.", Phase: phase.Step,
		Generation: 1, Entry: 2, Role: "next", PlanTask: "z"})

	taskA := func() string {
		t.Helper()
		var state, kind string
		var position, pass int
		if err := h.store.Pool().QueryRow(ctx, `select state, running_kind, position, pass from plan_tasks
			where issue = $1 and generation = 1 and task = 'a'`, key).Scan(&state, &kind, &position, &pass); err != nil {
			t.Fatalf("read task a: %v", err)
		}
		return fmt.Sprintf("%s %s/%d pass=%d", state, kind, position, pass)
	}
	failedSteps := func() int {
		t.Helper()
		var n int
		if err := h.store.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'step_record'
			and payload->>'task' = 'a' and payload->>'step' = '2' and payload->>'result' = 'failed'`).Scan(&n); err != nil {
			t.Fatalf("read the step records of task a: %v", err)
		}
		return n
	}
	if got := taskA(); got != "running step/2 pass=0" {
		t.Fatalf("the fixture is wrong, not the route: task a stands %s, want running step/2 pass=0", got)
	}
	report := HandoffCompleteRequest{GrantID: reporter.grant(t), Summary: "next fails a", Verdict: "fail", Commit: headSHA}

	answer := h.complete(report)
	if answer.Code != 200 {
		t.Fatalf("the fail at task a's step 2 answered %d %s, want 200: the core returns a to its own step 2, one pass on (server log: %v)",
			answer.Code, answer.Body.String(), h.serverLog.lines("ERROR"))
	}
	if got := taskA(); got != "running step/2 pass=1" {
		t.Fatalf("after the fail, task a stands %s, want running step/2 pass=1: back at its own step, one pass on", got)
	}
	if n := failedSteps(); n != 1 {
		t.Fatalf("after the fail, the record queued %d failed step records of task a's step 2, want 1", n)
	}

	replay := h.complete(report)
	if replay.Code >= 500 {
		t.Fatalf("a replay of the same fail answered %d %s, want no server error (server log: %v)", replay.Code, replay.Body.String(),
			h.serverLog.lines("ERROR"))
	}
	if got := taskA(); got != "running step/2 pass=1" {
		t.Fatalf("after a replay of the same fail (answered %d %s), task a stands %s, want running step/2 pass=1: no second return",
			replay.Code, replay.Body.String(), got)
	}
	if n := failedSteps(); n != 1 {
		t.Fatalf("after a replay of the same fail, the record queued %d failed step records of task a's step 2, want 1", n)
	}
}

func putReportPlacePlan(ctx context.Context, tx pgx.Tx, version record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep) error {
	records := record.NewStore()
	if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
		return err
	}
	if err := records.SetPassedHead(ctx, tx, version.Issue, version.Generation, "input", headSHA); err != nil {
		return err
	}
	return records.SetJoinedHeads(ctx, tx, version.Issue, version.Generation, "a", headSHA,
		map[string]string{"input": headSHA})
}
