package workflowcore

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mergeInputs gives each task of tasks, one per line of lines, what the core's take of its merge
// reads (S5, INFRA-3570): its witness on the issue's generation that its work is on main
// (TakenMerge, record.TakenMerges); the phase it stands at as the record holds it
// (MergeNoticePhase, record.StandingOfTask; the issue's own phase for a run with no plan rows),
// which only the words of the early merge notice read; and
// the pull request the run at its present place selected (DepartingPull), by the rule every reader
// of a task's run reads it by (record.TaskRunPullRequestRows, one read for the issue): the latest
// ordinary run of its place at the issue's generation, open or ended, as the engine's
// runPullRequestRow reads it — the row that run names, or its recorded absence where it names none
// or names a row its issue left behind — and not Known where the place has no run of the generation,
// so the core ranks the task's branch. A run with no plan rows reads the issue's merge pull request
// where its task stands at its merge, as the engine's scope of it does.
func (c Core) mergeInputs(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, tasks []workflow.Task) error {
	taken, err := record.TakenMerges(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	var selections map[string]record.RunPullRequestRow
	if slices.ContainsFunc(lines, func(l line) bool { return l.planned }) {
		if selections, err = record.TaskRunPullRequestRows(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	for i := range tasks {
		t, l := &tasks[i], lines[i]
		t.TakenMerge = workflow.PullRequestKey(taken[t.ID])
		if !l.planned {
			t.MergeNoticePhase = workflow.Phase(issue.Phase)
			if t.At < 1 || t.At > int64(len(l.phases)) || l.phases[t.At-1] != phase.Merging {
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
		run, ran := selections[l.task.Task]
		if !ran {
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
