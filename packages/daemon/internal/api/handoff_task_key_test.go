package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type taskStanding struct {
	task  string
	state record.TaskState
	place int
	pass  int
}

func seedTaskPlan(t *testing.T, h *harness, key string, s taskStanding) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: s.task, PlanVersion: 1, BlockText: "Task " + s.task + ".", State: record.TaskWaiting}}
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: s.task, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: 1, Task: s.task, Position: 2, Role: "tester", Type: "testing"}})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if s.place > 0 {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, s.task), record.TaskPlace{Kind: record.PlaceStep, Position: s.place}, record.TaskRunning); err != nil {
				return err
			}
		}
		if s.state == record.TaskStopped {
			if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, s.task), "task "+s.task+" of "+key+" was stopped by its owner"); err != nil {
				return err
			}
		}
		return records.PutReturnCounts(ctx, tx, key, 1, s.task, record.ReturnCounts{Pass: s.pass})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
}

func seedImplementerPass(t *testing.T, h *harness, key string, pass int) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutReturnCounts(ctx, tx, key, 1, "", record.ReturnCounts{Pass: pass})
	}); err != nil {
		t.Fatalf("seed the implementer's pass of %s: %v", key, err)
	}
}

func holdForTheStop(t *testing.T, h *harness, key string) {
	t.Helper()
	seedIssueAt(t, h, key, phase.Testing)
	setIssue(t, h, key, func(issue *record.Issue) {
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
	})
}

// The completion of an issue with plan rows names the task of its plan in its key, and its pass is
// that task's count of returns, never the implementer's phases row's: a new task at pass 0 takes no
// key an earlier task of the issue used. The task is the plan's one task whatever its state
// (record.StoredPlan.Task), a stopped one among them, whose issue is held for the stop. Each case
// writes its plan rows first and seeds the issue over them (recordtest.SeedAt).
func TestTheCompletionKeyNamesTheTaskOfAnIssueWithPlanRows(t *testing.T) {
	t.Parallel()
	h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	for _, tc := range []struct {
		name  string
		issue string
		seed  func(t *testing.T)
		want  string
	}{
		{
			name:  "the plan's one task, running at the tester's step",
			issue: "LEGION-208",
			seed: func(t *testing.T) {
				seedIssueAt(t, h, "LEGION-208", phase.Admitted)
				seedImplementerPass(t, h, "LEGION-208", 5)
				seedTaskPlan(t, h, "LEGION-208", taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 2})
				seedIssueAt(t, h, "LEGION-208", phase.Testing)
			},
			want: "handoff:LEGION-208:1:1:1:tester:testing:a:2:0::pass",
		},
		{
			name:  "the plan's one task, stopped by its owner, its issue held for the stop",
			issue: "LEGION-210",
			seed: func(t *testing.T) {
				seedTaskPlan(t, h, "LEGION-210", taskStanding{task: "a", state: record.TaskStopped, place: 2, pass: 4})
				holdForTheStop(t, h, "LEGION-210")
			},
			want: "handoff:LEGION-210:1:1:1:tester:testing:a:4:0::pass",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.seed(t)
			tester := newLiveClaim(t, h, tc.issue, claim.RoleTester)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}))
			if got := completionKeys(t, h, tc.issue); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("the completion keys of %s = %q, want [%q]", tc.issue, got, tc.want)
			}
		})
	}
}
