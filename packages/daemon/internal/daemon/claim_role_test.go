package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTheStepThatPreparesATaskRowWithNoBranchPreparesTheBranchItsBriefNames(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: key, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5})
	reviewer := mustClaimToken(t, key, claim.RoleReviewer)
	architect := mustClaimToken(t, key, claim.RoleArchitect)
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation},
		{Issue: key, Generation: 1, Task: "x", Position: 1, Role: string(claim.RoleReviewer), Type: planwords.TypeReview},
	})
	var task record.TaskID
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "x", PlanVersion: 1, BlockText: "Join a and c.", Needs: []string{"a", "c"}, State: record.TaskWaiting},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		task = storedTaskID(t, tx, records, key, 1, "x")
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
			return err
		}
		at := time.Now().UTC()
		_, err := records.StartRun(ctx, tx, task, place, record.RunStart{
			Claim: reviewer, StartedAt: at, Entry: record.RunEntry{Entry: 1},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "x", Step: 1, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
					Agent: string(reviewer), Generation: 1, StartedAt: &at}
			},
		})
		return err
	}); err != nil {
		t.Fatalf("seed the reviewer's first step of the joining task x of %s: %v", key, err)
	}
	prepares := func() string {
		t.Helper()
		var branch string
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			planned, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			run, found, err := records.RunOfClaim(ctx, tx, key, 1, reviewer)
			if err != nil || !found {
				t.Fatalf("read the reviewer's run: found %v, %v", found, err)
			}
			branch, err = preparationOfRun(ctx, tx, records, planned, run)
			return err
		}); err != nil {
			t.Fatalf("read the branch the reviewer's step prepares: %v", err)
		}
		return branch
	}

	if got, want := prepares(), claim.IssueBranch(key); got != want {
		t.Errorf("the step of a task whose row holds no branch prepares %q, want %q, the branch its brief names", got, want)
	}
	var assigned string
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		assigned, err = records.AssignTaskBranch(ctx, tx, task)
		return err
	}); err != nil {
		t.Fatalf("give task x its branch: %v", err)
	}
	if assigned == claim.IssueBranch(key) {
		t.Fatalf("UNKNOWN: task x's assigned branch is the issue branch %q, so this test cannot tell the two apart", assigned)
	}
	if got := prepares(); got != assigned {
		t.Errorf("the step of a task with its own branch prepares %q, want %q", got, assigned)
	}
}
