package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func mergeTaskState(t *testing.T, pool *pgxpool.Pool, issue record.Issue, task string) record.TaskState {
	t.Helper()
	var state record.TaskState
	if err := pool.QueryRow(t.Context(), `select state from plan_tasks where issue = $1 and generation = $2 and task = $3`, issue.Key, issue.Generation, task).Scan(&state); err != nil {
		t.Fatalf("read task %s of generation %d: %v", task, issue.Generation, err)
	}
	return state
}

// afterEarlyMerge starts at the state the defect paths must accept. Delivering the merge here
// would exercise merge routing first, hiding a failure in the check or defect gate.
func afterEarlyMerge(t *testing.T, rig *waitRig) record.Issue {
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	root := storedIssue(t, rig.pool, waitRoot)
	root.Merge = record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge, MergedAt: waitMergedAt}
	seedAt(t, rig.pool, root, phase.Implementing)
	branch := claim.IssueBranch(root.Key)
	seedTasks(t, rig.pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"implementer", "reviewer", "architect"}, state: record.TaskDone, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"implementer-2", "reviewer-2", "architect"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
	seedTaskBranch(t, rig.pool, root.Key, "a", branch)
	seedTaskBranch(t, rig.pool, root.Key, "b", branch+".b")
	seedPR(t, rig.pool, record.PullRequest{Issue: root.Key, Repo: waitRepo, Number: waitRootNumber,
		Branch: branch, Base: "main", HeadSHA: headOne, MergeSHA: waitRootMerge, MergedAt: waitMergedAt,
		State: record.PullRequestMerged, Failing: []string{}})
	stillOpen(t, rig.pool, root.Key, phase.Implementing, "loading the early-merge state")
	return root
}

func TestAFailedProductionCheckOfAnEarlyMergeRecordsItsDefect(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	root := afterEarlyMerge(t, rig)
	const report = "The new page serves a stale widget."
	check := record.ProductionCheck{Issue: root.Key, Task: "a", Generation: root.Generation,
		Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, Role: claim.RoleTester}
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.productionFail(ctx, tx, &check, report)
	})
	rows := rig.defectRows(root.Key)
	if len(rows) != 1 || rows[0].kind != record.DefectKindProduction || rows[0].carriedBy != 0 {
		t.Fatalf("the early production failure left defects %+v; want one production defect waiting for the next generation", rows)
	}
	stillOpen(t, rig.pool, root.Key, phase.Implementing, "the failure of the early merge's check")
	if b := mergeTaskState(t, rig.pool, root, "b"); b != record.TaskRunning {
		t.Fatalf("b stands %q after the production failure, want its current step to keep running", b)
	}
}

func TestADefectOfAnEarlyMergedTasksRetroIsTaken(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	root := afterEarlyMerge(t, rig)
	implementer := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		r := record.NewStore()
		if err := r.MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, rig.now, true); err != nil {
			return err
		}
		retro := record.TaskRetroKey{Issue: root.Key, Generation: root.Generation, Task: "a"}
		if err := r.MarkTaskRetroStarted(t.Context(), tx, retro, rig.now); err != nil {
			return err
		}
		return r.OpenTaskRetro(t.Context(), tx, retro, root.Tree, rig.now, rig.now.Add(time.Hour), implementer, 0)
	})
	report := intake.DefectReport{Issue: root.Key, Role: claim.RoleImplementer, By: implementer, Head: headOne, Text: "The merged widget cannot be disabled."}
	result := rig.fact(report)
	if result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectRecorded {
		t.Fatalf("a's open retro reported beside b's implementation, got %+v; want a recorded defect", result)
	}
	rows := rig.defectRows(root.Key)
	if len(rows) != 1 || rows[0].id != result.Defect.Defect || rows[0].carriedBy != 0 {
		t.Fatalf("the early retro report left defects %+v; want the one in the answer, still uncarried", rows)
	}
	stillOpen(t, rig.pool, root.Key, phase.Implementing, "the early retro's defect")
}

func TestAFailedCheckOfAnEarlyMergeWaitsWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	root := afterEarlyMerge(t, rig)
	const id = "c-after"
	failing := check(id, waitRootMerge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)
	rig.read(root.Key, answerOf(root.Key, nil, failing))
	stillOpen(t, rig.pool, root.Key, phase.Implementing, "a failing agreed check after a's merge")
	if b := mergeTaskState(t, rig.pool, root, "b"); b != record.TaskRunning {
		t.Fatalf("b stands %q after the failing read, want it to keep running", b)
	}
	seen := rig.stored(root.Key)
	if len(seen.Checks) != 1 || seen.Checks[0].ID != id {
		t.Fatalf("the stored wait shows checks %+v; want the failed %s while b implements", seen.Checks, id)
	}
}

// An early take of a's merge, while b still works, ends no change: the issue's open next change
// stays open and the defect it carries for b stays unmerged. Only the issue-final move ends the
// change (changeMerged), and the take's writer (writeTake) runs it for the core's final take alone.
func TestAnEarlyMergeKeepsTheChangesDefects(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	root := afterEarlyMerge(t, rig)
	id := rig.seedDefect(root.Key, "The earlier change left the widget enabled.")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.CarryDefects(t.Context(), tx, root.Key, root.Generation, "b", []int64{id}); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `update issues set next_change = generation where key = $1`, root.Key); err != nil {
			return err
		}
		// a stands at its merge again, its own pull request merged, for the early take of it.
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), record.TaskPlace{Kind: record.PlaceMerge},
			record.TaskRunning)
	})
	onTask(t, rig.pool, rig.engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := rig.engine.store.PullRequestRowByNumber(ctx, tx, waitRepo, waitRootNumber)
		if err != nil {
			return err
		}
		return rig.engine.writeTake(ctx, tx, s, pr, false, false)
	})
	if got := storedIssue(t, rig.pool, root.Key); got.NextChange != root.Generation {
		t.Errorf("a's early take left change %d, want change %d to stay open", got.NextChange, root.Generation)
	}
	var merged bool
	if err := rig.pool.QueryRow(t.Context(), `select merged_at is not null from defects where id = $1`, id).Scan(&merged); err != nil {
		t.Fatal(err)
	}
	if merged {
		t.Fatal("a's early merge marked the current change's carried defect merged while b still works")
	}
}
