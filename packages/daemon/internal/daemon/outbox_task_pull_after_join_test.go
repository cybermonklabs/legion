package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Task e, a reviewer's alone, needs d, whose branch stands at main, so e's join leaves e's branch
// holding nothing main lacks and opens no pull request. Then a commit lands on e's branch, and
// GitHub's push of it reaches the real workflow engine, which asks the open of e's pull request: a
// task_branch row that asks it (record.TaskBranch.OpenPullRequest). The row's run compares e's
// branch with main on the fake GitHub, as the join's own open does (openTaskPullRequest):
//   - "a commit main lacks": the row opens e's pull request, of e's branch against main, titled
//     `LEGION-208: e` with the issue's `Dispatch:` line, as the implement App; GitHub's opened of
//     it, applied through the engine, records it as e's own pull request;
//   - "control: nothing main lacks": the push moves e's branch to main's new head, and the row
//     opens none, with no error;
//   - "control: its own pull request closed": e's own pull request, closed without a merge, is
//     recorded after the ask and before the row runs, and the row opens none.
//
// The fault it catches is a commit after the join that no pull request of e ever holds (its
// control: the row's run without the open, under which the first case finds no pull request), a
// pull request opened over one of e's own (its control: the run without its read of e's own pull
// request), and one opened for a branch at its base, which GitHub refuses (its control: the run
// without the compare).
func TestACommitOnTheBranchOfATaskWithNoPullRequestOpensItsPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// ahead commits on e's branch where the push moves it to main's new head otherwise.
		ahead bool
		// closedOwn records e's own pull request closed before the row runs.
		closedOwn bool
	}{
		{name: "a commit main lacks", ahead: true},
		{name: "control: nothing main lacks"},
		{name: "control: its own pull request closed", ahead: true, closedOwn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "d"}, plannedTask{id: "e", needs: []string{"d"}, stepType: stepplan.TypeReview})
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, "d"), rig.github.Head(t, "main"))
			rig.run(t, "e")
			branch := rig.branch(t, "e")
			if pulls := rig.github.PullRequests(); len(pulls) != 0 {
				t.Fatalf("setup: the pull requests GitHub holds after e's join = %+v; want none: e's branch holds nothing main lacks", pulls)
			}
			if e := rig.task(t, "e"); e.State != record.TaskRunning || e.StepWait == record.StepWaitJoin {
				t.Fatalf("setup: after its join e is %s waiting %q; want it running its step", e.State, e.StepWait)
			}

			before := rig.github.Head(t, branch)
			var after string
			if tc.ahead {
				after = rig.github.Commit(t, branch, map[string]string{"cleanup.txt": "cleanup\n"}, "e: a neutral cleanup")
			} else {
				after = rig.github.Commit(t, "main", map[string]string{"main.txt": "main moved\n"}, "main moved")
				git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, after)
			}
			applyAsGitHub(t, rig, "push-e", intake.Push{Repo: taskBranchIssue.Repo, Branch: branch, Before: before, After: after,
				Pusher: "legion-implement[bot]", Sender: "legion-implement[bot]"})

			opens := taskPullOpenRows(t, rig, "e")
			if len(opens) != 1 {
				t.Fatalf("the outbox holds %d rows asking the open of e's pull request after the push; want one", len(opens))
			}
			if tc.closedOwn {
				asAFact(t, rig, "record e's own pull request closed", func(ctx context.Context, tx pgx.Tx) error {
					return rig.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: taskBranchIssue.Key, Repo: taskBranchIssue.Repo, Number: 7,
						Branch: branch, Base: "main", HeadSHA: after, State: record.PullRequestClosed, MergeState: record.MergeStateClean, Failing: []string{}})
				})
			}
			if err := rig.execute(opens[0]); err != nil {
				t.Fatalf("the row asking the open of e's pull request answered %v; want it finished", err)
			}

			pulls := rig.github.PullRequests()
			if !tc.ahead || tc.closedOwn {
				if len(pulls) != 0 {
					t.Fatalf("the pull requests GitHub holds after the row ran = %+v; want none", pulls)
				}
				return
			}
			if len(pulls) != 1 {
				t.Fatalf("the pull requests GitHub holds after the row ran = %+v; want the one Legion opens for task e", pulls)
			}
			if wrong := legionPullRequest(pulls[0], "e", branch, "main"); wrong != "" {
				t.Fatalf("the pull request Legion opened for task e = %+v: %s", pulls[0], wrong)
			}
			applyAsGitHub(t, rig, "opened-e", intake.PullRequestOpened{Repo: taskBranchIssue.Repo, Number: pulls[0].Number, Branch: branch,
				Base: "main", HeadSHA: after, UpdatedAt: time.Now()})
			own := ownPullOfTask(t, rig, "e")
			if own == nil || own.Number != pulls[0].Number || own.State != record.PullRequestOpen || own.HeadSHA != after {
				t.Fatalf("task e's own pull request after GitHub's opened = %+v; want #%d open at %s", own, pulls[0].Number, after)
			}
		})
	}
}

// applyAsGitHub applies fact under id through the rig's handlers, the real workflow engine, as the
// intake applies a GitHub event, and fails the test on an error or a refusal.
func applyAsGitHub(t *testing.T, rig *taskBranchRig, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), rig.pool, "github", id, fact, rig.runner.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: refusal %+v, error %v", id, result.Refusal, err)
	}
}

// taskPullOpenRows is the id of each task_branch row of task of taskBranchIssue whose payload asks
// the open of the task's pull request, oldest first.
func taskPullOpenRows(t *testing.T, rig *taskBranchRig, task string) []int64 {
	t.Helper()
	var ids []int64
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from outbox where issue = $1 and kind = $2 and payload->>'task' = $3
			and payload->>'openPullRequest' = 'true' order by id`, taskBranchIssue.Key, string(record.OutboxKindTaskBranch), task)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}); err != nil {
		t.Fatalf("read the rows asking the open of task %s's pull request: %v", task, err)
	}
	return ids
}

// ownPullOfTask is task's own pull request as the record ranks it (record.Store.PullRequestRowOfTask),
// nil for none.
func ownPullOfTask(t *testing.T, rig *taskBranchRig, task string) *record.PullRequest {
	t.Helper()
	var own *record.PullRequest
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		own, err = rig.records.PullRequestRowOfTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, task))
		return err
	}); err != nil {
		t.Fatalf("read task %s's own pull request: %v", task, err)
	}
	return own
}
