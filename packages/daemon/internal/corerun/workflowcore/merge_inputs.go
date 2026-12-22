package workflowcore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mergeInputs gives each task of tasks, one per line of lines, what the core's take of its merge
// reads: its witness on the issue's generation that its work is on main
// (TakenMerge, record.TakenMerges); the phase it stands at as the record holds it
// (MergeNoticePhase, record.StandingOfTask; the issue's own phase for a run with no plan rows),
// which only the words of the early merge notice read; and
// the pull request the run at its present place selected (DepartingPull), by the rule every reader
// of a task's run reads it by (record.PlanPullRequests.Run, of the load's one read of the issue's
// pull requests): the latest ordinary run of its place at the issue's generation — the row that run
// names, or its recorded absence where it names none or names a row its issue left behind — and not
// Known where the place has no such run, so the core ranks the task's branch. Before the task's
// merge only an open run selects, the one the move into merging carries to the merger (the engine's
// startPullFrom); a run that ended there selects nothing, as the engine's startPull ranks the
// task's branch for the merger then: the pass the merge's gate holds ends its run, and its move
// into the merge comes at a later fact. At the merge the merge run selects, open or ended, as the
// engine's runPullRequestRow reads it. A run with no plan rows reads the issue's merge pull request
// where its task stands at its merge, as the engine's scope of it does. At or before its merge,
// the sole merge task with no implementation can select an eligible linked merge if it has no
// own request. A handed entry already carries its selection.
func (c Core) mergeInputs(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, lines []line, tasks []workflow.Task, pulls record.PlanPullRequests, handedMerge bool) error {
	taken, err := record.TakenMerges(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	for i := range tasks {
		t, l := &tasks[i], lines[i]
		t.TakenMerge = workflow.PullRequestKey(taken[t.ID])
		if !l.planned {
			t.MergeNoticePhase = workflow.Phase(issue.Phase)
			if !l.mergingAt(t.At) {
				continue
			}
			pr, err := c.store.MergePullRequestRow(ctx, tx, issue.Key, "")
			if err != nil {
				return err
			}
			if pr != nil {
				t.DepartingPull = selectionOf(pr)
			}
			continue
		}
		at, _ := record.StandingOfTask(issue, l.task, l.phases)
		t.MergeNoticePhase = workflow.Phase(at)
		run, ran := pulls.Run(l.task.Task)
		selectedByRun := ran && (run.Open || l.mergingAt(t.At))
		if !handedMerge && (!selectedByRun || run.Named == nil) && linkedOnlyCandidate(t, l, tasks) {
			pr, err := c.flow.LinkedOnlyMerge(ctx, tx, issue, stored, t.ID)
			if err != nil {
				return err
			}
			if pr != nil {
				t.DepartingPull = selectionOf(pr)
				continue
			}
		}
		if !selectedByRun {
			continue
		}
		t.DepartingPull = workflow.MergeEntryPull{Known: true}
		if run.Named == nil {
			continue
		}
		pr, err := c.selectedRow(ctx, tx, run)
		if err != nil {
			return err
		}
		if pr != nil && !c.flow.LeftBehind(&issue, pr) {
			t.DepartingPull = selectionOf(pr)
		}
	}
	return nil
}

func linkedOnlyCandidate(t *workflow.Task, l line, tasks []workflow.Task) bool {
	if t.PullNumber != 0 || t.State == workflow.TaskDone || t.State == workflow.TaskVerifying ||
		(!l.mergingAt(t.At) && !l.mergingAt(t.At+1)) {
		return false
	}
	for _, step := range t.Line {
		if step.Implements {
			return false
		}
	}
	for i := range tasks {
		if &tasks[i] != t && workflow.Merges(tasks[i]) {
			return false
		}
	}
	return true
}

// selectedRow is the row of the pull request run names: its row among the issue's rows
// (record.RunPullRequestRow.Row), else the row the record holds under the repository it names or
// the configured rename of it; nil where the record holds none.
func (c Core) selectedRow(ctx context.Context, tx pgx.Tx, run record.RunPullRequestRow) (*record.PullRequest, error) {
	if run.Row != nil {
		return run.Row, nil
	}
	return ghrepo.Under(c.flow.RepositoryRenames(), run.Named.Repo, func(name string) (*record.PullRequest, error) {
		return c.store.PullRequestRowByNumber(ctx, tx, name, run.Named.Number)
	})
}

// selectionOf is pr as a run's selection of its task's merge (workflow.MergeEntryPull): known, by its
// repository and number, its state, and whether it merged into another issue's branch.
func selectionOf(pr *record.PullRequest) workflow.MergeEntryPull {
	return workflow.MergeEntryPull{Known: true, Key: workflow.PullRequestKey{Repo: pr.Repo, Number: int64(pr.Number)}, State: string(pr.State),
		MergedIntoIssueBase: pr.MergedIntoIssueBase}
}
