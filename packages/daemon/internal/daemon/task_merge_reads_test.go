package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The issue's reviewing phase must not give the merging task's pull request the reviewing
// task's retries. The reviewing task on the same issue is the control: it still gets a ladder
// or follow, so simply turning off retries for the issue fails too.
func TestMergeStateReadSchedulingFollowsEachTask(t *testing.T) {
	t.Parallel()
	for _, state := range []record.TaskState{record.TaskRunning, record.TaskHeld} {
		t.Run(string(state), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			prs := seedTaskPullReads(t, pool, state)
			merging := pullReadOf(prs[0].Repo, prs[0].Number)
			reviewing := pullReadOf(prs[1].Repo, prs[1].Number)

			t.Run("incomplete startup read", func(t *testing.T) {
				w := readRuntime(pool, "", quietLogger())
				w.ladderAtStart(t.Context(), prs[0].Issue, merging)
				w.ladderAtStart(t.Context(), prs[1].Issue, reviewing)
				_, mergingQueued := w.mergeStateQueued[merging]
				_, reviewingQueued := w.mergeStateQueued[reviewing]
				if mergingQueued || !reviewingQueued {
					t.Fatalf("ladders queued for merging #%d = %t, reviewing #%d = %t; want false, true", merging.number, mergingQueued, reviewing.number, reviewingQueued)
				}
			})
			t.Run("failed startup read by number", func(t *testing.T) {
				w := readRuntime(pool, "", quietLogger())
				w.startReadFailed(t.Context(), startRead{issue: prs[0].Issue, pull: merging})
				w.startReadFailed(t.Context(), startRead{issue: prs[1].Issue, pull: reviewing})
				assertTaskBaseReads(t, w, merging, reviewing, prs[1].HeadSHA)
			})
			t.Run("failed startup read by task", func(t *testing.T) {
				w := readRuntime(pool, "", quietLogger())
				w.startReadFailed(t.Context(), startRead{issue: prs[0].Issue, task: "a"})
				w.startReadFailed(t.Context(), startRead{issue: prs[1].Issue, task: "b"})
				assertTaskBaseReads(t, w, merging, reviewing, prs[1].HeadSHA)
			})
			t.Run("base push", func(t *testing.T) {
				w := readRuntime(pool, "", quietLogger())
				pushOntoMain(t, pool, w, "main-moved")
				assertTaskBaseReads(t, w, merging, reviewing, "")
			})
			mergeBothTaskPulls(t, pool, prs)
		})
	}
}

func assertTaskBaseReads(t *testing.T, w *workflowRuntime, merging, reviewing pullRead, reviewingHead string) {
	t.Helper()
	batch := w.baseReads[w.baseReadOf[merging]]
	if batch == nil {
		t.Fatalf("no base batch for merging pull request #%d", merging.number)
	}
	mergeRead, mergeOwed := batch.owed[merging]
	reviewRead, reviewOwed := batch.owed[reviewing]
	if !mergeOwed || !mergeRead.once || !mergeRead.climb || !reviewOwed || reviewRead.once || reviewRead.head != reviewingHead || reviewRead.climb != (reviewingHead == "") {
		t.Fatalf("base batch owes merging #%d %+v and reviewing #%d %+v; want one read of the merging head and a ladder of the reviewing head (%q)",
			merging.number, mergeRead, reviewing.number, reviewRead, reviewingHead)
	}
}

// An already queued observation still applies while the other task keeps the issue in reviewing.
// The reviewing task's otherwise current observation is the control: it must not reach Dispatch.
func TestOutboxForwardMergeReadUsesItsOwnTasksStanding(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	prs := seedTaskPullReads(t, pool, record.TaskRunning)
	records := record.NewStore()
	var reads [2]record.ForwardMergeRead
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, pr := range prs {
			reads[i] = record.ForwardMergeRead{ID: "obs-" + pr.Task, Generation: uint64(pr.Generation), Task: pr.Task,
				Repo: pr.Repo, Number: pr.Number, BaseBranch: pr.Base, From: "approved-" + pr.Task, Head: pr.HeadSHA}
			pr.ForwardRead = &record.ForwardRead{ForwardMergeRead: reads[i]}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client := &forwardMergeDispatch{answer: dispatch.ForwardMergeAnswer{
		From: reads[0].From, To: reads[0].Head, Reason: "test repository is not available",
	}}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE"}, quietLogger(), workflowtest.Core)
	runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}}
	for i, read := range reads {
		row := record.OutboxRow{ID: int64(i + 1), Issue: prs[i].Issue}
		if err := runner.forwardMergeRead(t.Context(), row, read); err != nil {
			t.Fatalf("read of pull request #%d: %v", read.Number, err)
		}
		var stored *record.PullRequest
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) (err error) {
			stored, err = records.PullRequestRowByNumber(ctx, tx, read.Repo, read.Number)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if stored == nil || stored.ForwardRead == nil || (stored.ForwardRead.Answer != nil) != (i == 0) {
			t.Errorf("pull request #%d after its outbox read: %+v; want answered=%t", read.Number, stored, i == 0)
		}
	}
	if got := client.calls.Load(); got != 1 {
		t.Fatalf("Dispatch read %d pull requests; want one, for the merging task", got)
	}
	mergeBothTaskPulls(t, pool, prs)
}

func seedTaskPullReads(t *testing.T, pool *store.Pool, firstState record.TaskState) [2]record.PullRequest {
	t.Helper()
	issue := record.Issue{Key: "CAPTURE-1", Project: "CAPTURE", Tree: "CAPTURE-1", Repo: "acme/widgets",
		GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "two task pull requests", Phase: phase.Reviewing,
		Generation: 1, Status: "needs_review", Rank: "U", LastDispatchSeq: 1}
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "task-pulls", Source: record.PlanSourceOwner, GivenAt: captureHeadUpdated}
	tasks := []record.PlanTask{
		{Issue: issue.Key, Generation: 1, PlanVersion: 1, Task: "a", BlockText: "Change a.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
		{Issue: issue.Key, Generation: 1, PlanVersion: 1, Task: "b", BlockText: "Change b.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
	}
	var steps []record.PlanStep
	for _, task := range tasks {
		steps = append(steps,
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: task.Task, Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"})
	}
	records := record.NewStore()
	var prs [2]record.PullRequest
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for i, task := range tasks {
			id := storedTaskID(t, tx, records, issue.Key, 1, task.Task)
			branch, err := records.AssignTaskBranch(ctx, tx, id)
			if err != nil {
				return err
			}
			pr := openOn(86+i, branch, "head-"+task.Task)
			pr.Task, pr.Base, pr.Generation = task.Task, "main", int64(issue.Generation)
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			prs[i] = pr
			if i == 0 && firstState == record.TaskHeld {
				if err := records.HoldTask(ctx, tx, id, ""); err != nil {
					return err
				}
			}
		}
		plan, err := records.Plan(ctx, tx, issue.Key, 1)
		if err != nil {
			return err
		}
		if !plan.MergesTask("a") || !plan.MergesTask("b") {
			return fmt.Errorf("both tasks must merge their own pull request, got %v", plan.MergingTasks())
		}
		return writesAsSeeded(ctx, tx, records, issue)
	}); err != nil {
		t.Fatalf("seed task pull requests: %v", err)
	}
	return prs
}

func mergeBothTaskPulls(t *testing.T, pool *store.Pool, prs [2]record.PullRequest) {
	t.Helper()
	w := readRuntime(pool, "", quietLogger())
	records := record.NewStore()
	for i, pr := range prs {
		if i != 0 {
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, pr.Issue, uint64(pr.Generation), pr.Task)
				if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
					return err
				}
				issue, err := records.Issue(ctx, tx, pr.Issue)
				if err != nil {
					return err
				}
				if issue == nil {
					return fmt.Errorf("no record of %s before task %s merges", pr.Issue, pr.Task)
				}
				return w.engine.WriteIssue(ctx, tx, *issue)
			}); err != nil {
				t.Fatal(err)
			}
		}
		applyFact(t, pool, "github", "merged-task-"+pr.Task, intake.PullRequestMerged{
			Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Base: pr.Base,
			MergeSHA: "merge-" + pr.Task, MergedAt: captureHeadUpdated.Add(time.Duration(i+1) * time.Minute),
		}, w.handlers...)
		got, err := w.pullRequestRow(t.Context(), pullReadOf(pr.Repo, pr.Number))
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || got.State != record.PullRequestMerged || !got.MergedAsOwn || got.Task != pr.Task {
			t.Fatalf("pull request #%d = %+v; want the merge of task %s", pr.Number, got, pr.Task)
		}
	}
}
