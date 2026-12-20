package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The record writes an engine move makes to a started task keep the state, head, merge into an
// issue's branch, repository and number of its own pull request, as the task loads them: the copy's
// premise on EngineWrite.engineMove for a task that has started. Task m, which needs a and so merges,
// stands at its merge, then takes its own branch (record.Store.AssignTaskBranch), the first give of
// its slug, a holding the issue's own, and its own pull request on that branch. Each write follows the
// last, as moves of m write them: back to its first step
// (record.Store.MoveTask), the wait for its join a start there writes (WaitForJoin), on to its second
// step and into its merge, the give of its branch again (AssignTaskBranch, which a start at the first
// step makes), and the take of its merge, done there. The pull request is open in one case and merged
// into another issue's branch in the other, so each of the five fields is read at a value no other
// case holds.
func TestPremiseAMovesWritesKeepAStartedTasksPullRequest(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	type pull struct {
		state, head         string
		mergedIntoIssueBase bool
		repo                string
		number              int64
	}
	for _, tc := range []struct {
		name string
		pr   record.PullRequest
		want pull
	}{
		{name: "open", pr: record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h-m", Number: 43},
			want: pull{state: "open", head: "h-m", repo: "sjawhar/legion", number: 43}},
		{name: "merged into another issue's branch", pr: record.PullRequest{State: record.PullRequestMerged, HeadSHA: "h-m2", MergeSHA: "x-m2",
			MergedIntoIssueBase: true, Number: 44},
			want: pull{state: "merged", head: "h-m2", mergedIntoIssueBase: true, repo: "sjawhar/legion", number: 44}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			var branch string
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, false, contractTask{id: "a", roles: pair}, contractTask{id: "m", needs: []string{"a"}, roles: pair}); err != nil {
					return err
				}
				records := record.NewStore()
				give := func(task string) error {
					id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
					if err != nil {
						return err
					}
					branch, err = records.AssignTaskBranch(ctx, tx, id)
					return err
				}
				if err := give("a"); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "m", contractMerge, record.TaskRunning); err != nil {
					return err
				}
				return give("m")
			})
			if branch == "" || branch == claim.IssueBranch(issueKey) {
				t.Fatalf("m was given the branch %q, want one of its own beside the issue's: this case proves nothing", branch)
			}
			pr := tc.pr
			pr.Branch = branch
			r.seedPullRequest(pr)
			read := func(after string) {
				t.Helper()
				for _, task := range r.load(workflow.Event{}).Tasks {
					if task.ID != "m" {
						continue
					}
					got := pull{state: task.PullState, head: task.PullHead, mergedIntoIssueBase: task.PullMergedIntoIssueBase, repo: task.PullRepo, number: task.PullNumber}
					if got != tc.want {
						t.Fatalf("after %s task m's own pull request loads as %+v, want %+v", after, got, tc.want)
					}
					return
				}
				t.Fatalf("after %s the plan loads no task m", after)
			}
			read("the seed, where m stands at its merge on its branch " + branch)
			records := record.NewStore()
			for _, write := range []struct {
				name  string
				write func(ctx context.Context, tx pgx.Tx, id record.TaskID) error
			}{
				{"the move back to its first step", func(ctx context.Context, tx pgx.Tx, id record.TaskID) error {
					return records.MoveTask(ctx, tx, id, contractStep(1), record.TaskRunning)
				}},
				{"the wait for its join", func(ctx context.Context, tx pgx.Tx, _ record.TaskID) error {
					_, err := records.WaitForJoin(ctx, tx, issueKey, 7, "m", epoch)
					return err
				}},
				{"the move on to its second step", func(ctx context.Context, tx pgx.Tx, id record.TaskID) error {
					return records.MoveTask(ctx, tx, id, contractStep(2), record.TaskRunning)
				}},
				{"the move into its merge", func(ctx context.Context, tx pgx.Tx, id record.TaskID) error {
					return records.MoveTask(ctx, tx, id, contractMerge, record.TaskRunning)
				}},
				{"the give of its branch again", func(ctx context.Context, tx pgx.Tx, id record.TaskID) error {
					again, err := records.AssignTaskBranch(ctx, tx, id)
					if err == nil && again != branch {
						t.Fatalf("the give of m's branch again answered %q, want %q, the branch it holds", again, branch)
					}
					return err
				}},
				{"the take of its merge", func(ctx context.Context, tx pgx.Tx, id record.TaskID) error {
					return records.MoveTask(ctx, tx, id, contractMerge, record.TaskDone)
				}},
			} {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "m")
					if err != nil {
						return err
					}
					return write.write(ctx, tx, id)
				})
				read(write.name)
			}
		})
	}
}
