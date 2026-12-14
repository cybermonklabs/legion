package workflowcore

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Load builds the State of issue subject in tx: the issue's row, its owning architect, whether its
// tree lingers, the plan of its generation with each task's line and standing, its phases rows,
// the runs whose start raised each place's latest entry, the pull request of the task a report
// names, and, from what the runner keeps, the tasks still owed and the last effect id minted.
// Applied is left empty: the runner answers every spent key before the step, so the key of the
// event it loads for is never one the issue applied.
func (c Core) Load(ctx context.Context, tx pgx.Tx, subject string, e workflow.Event, kept corerun.Kept[workflow.Effect]) (workflow.State, error) {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return workflow.State{}, err
	}
	if issue == nil {
		return workflow.State{}, fmt.Errorf("load the workflow state of %s: the record holds no such issue", subject)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return workflow.State{}, err
	}
	walk, err := record.ReadOwnerWalk(ctx, c.store, tx, project, issue.Tree)
	if err != nil {
		return workflow.State{}, err
	}
	owner, err := walk.Architect(*issue, false)
	if err != nil {
		return workflow.State{}, err
	}
	lingers, err := record.TreeLingers(ctx, c.store, tx, issue.Tree)
	if err != nil {
		return workflow.State{}, err
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return workflow.State{}, err
	}
	s := workflow.State{Issue: issue.Key, Tree: issue.Tree, Generation: int64(issue.Generation), Owner: string(owner),
		Lingers: lingers, MergerOwed: issue.MergerCompletionOwed, Attests: stored != nil && stored.TaskAttestations,
		MovedAt: timeOf(issue.MovedAt), Owed: owedOf(kept.Effects), LastEffect: kept.Minted}
	lines := linesOf(stored)
	for _, l := range lines {
		steps, err := l.lineSteps(issue.Project, issue.Key)
		if err != nil {
			return workflow.State{}, err
		}
		state, why := l.state(*issue)
		s.Tasks = append(s.Tasks, workflow.Task{ID: l.task.Task, Line: steps, At: l.place(l.task.Place), State: state,
			StoppedReason: why, Pass: int64(l.task.Counts.Pass)})
	}
	if s.Rows, err = c.rows(ctx, tx, subject, lines); err != nil {
		return workflow.State{}, err
	}
	if s.Runs, err = c.runs(ctx, tx, *issue, lines); err != nil {
		return workflow.State{}, err
	}
	if e.Kind == workflow.EventReport {
		if s.PullRequest, err = c.pullRequest(ctx, tx, subject, stored, e.Report.Task); err != nil {
			return workflow.State{}, err
		}
	}
	return s, nil
}

// rows is each phases row of issue that stands at a place of a task's line, as the core reads it,
// in the order of task, place and role. A row of no step of the plan, the architect's among them,
// is no row of the core's, and neither is a row holding nothing the core reads, such as the one the
// engine's start of a step's first run writes: the core reads a missing row as that empty one.
func (c Core) rows(ctx context.Context, tx pgx.Tx, issue string, lines []line) ([]workflow.Row, error) {
	phases, err := c.store.Phases(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var rows []workflow.Row
	for _, row := range phases {
		if row.Role == claim.RoleArchitect {
			continue
		}
		l, ok := lineOf(lines, row.StepTask)
		if !ok {
			continue
		}
		place := l.rowPlace(row)
		if place == 0 {
			continue
		}
		read := workflow.Row{Task: l.task.Task, Place: place, Role: string(row.Role), Claim: string(row.Claim),
			Commit: row.HandoffCommit, Verdict: row.Verdict, Summary: row.Summary, Record: row.HandoffRecord,
			Version: int64(row.HandoffVersion), Report: row.HandoffReport, Session: row.HandoffSession, Completed: timeOf(row.CompletedAt)}
		if row.Decision != nil {
			read.Decision.State, read.Decision.Head = row.Decision.State, row.Decision.Head
		}
		if reflect.DeepEqual(read, workflow.Row{Task: read.Task, Place: read.Place, Role: read.Role}) {
			continue
		}
		rows = append(rows, read)
	}
	slices.SortFunc(rows, func(x, y workflow.Row) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	})
	return rows, nil
}

// runs is each run of issue's generation whose start raised the latest entry of its role at its
// place (record.Store.EntryRuns), at a place of its task's line, in the order of task, place, role
// and entry. Given says the run's entry holds the task its start wrote (record.RunEntry.Task).
func (c Core) runs(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line) ([]workflow.Run, error) {
	entries, err := c.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	var runs []workflow.Run
	for _, run := range entries {
		if run.Ref.Generation() != issue.Generation || run.Entry.Entry <= 0 {
			continue
		}
		l, ok := lineOf(lines, run.Ref.Task().String())
		if !ok || !l.planned {
			continue
		}
		place := l.place(record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()})
		if place == 0 {
			continue
		}
		runs = append(runs, workflow.Run{Task: l.task.Task, Place: place, Role: string(run.Role), Claim: string(run.Claim),
			Entry: run.Entry.Entry, MovedBack: run.Entry.MovedBack, Given: run.Entry.Task != ""})
	}
	slices.SortFunc(runs, func(x, y workflow.Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role), cmp.Compare(x.Entry, y.Entry))
	})
	return runs, nil
}

// pullRequest is the pull request of task as the engine's completion reads it: the one the latest
// run of the task's place names, where that place has a run (none where the run names none), else
// the task's own; the issue's merge pull request for a run with no plan rows.
func (c Core) pullRequest(ctx context.Context, tx pgx.Tx, issue string, stored *record.StoredPlan, task string) (workflow.PullRequest, error) {
	var pr *record.PullRequest
	var err error
	switch row, ok := stored.TaskOf(task); {
	case stored == nil:
		pr, err = c.store.MergePullRequestRow(ctx, tx, issue)
	case !ok:
		return workflow.PullRequest{}, nil
	default:
		var ran bool
		if pr, ran, err = c.store.PullRequestRowOfLatestRun(ctx, tx, row.ID, row.Place); err == nil && !ran {
			pr, err = c.store.PullRequestRowOfTask(ctx, tx, row.ID)
		}
	}
	if err != nil || pr == nil {
		return workflow.PullRequest{}, err
	}
	return workflow.PullRequest{State: string(pr.State), Head: pr.HeadSHA}, nil
}

// owedOf is each task kept as owed (an owe_task or owe_entry effect the runner keeps until its
// delivery, or the close or moot of its wait, settles it), in effect order.
func owedOf(kept []workflow.Effect) []workflow.Owed {
	var owed []workflow.Owed
	for _, f := range kept {
		if f.Kind != workflow.EffectOweTask && f.Kind != workflow.EffectOweEntry {
			continue
		}
		owed = append(owed, workflow.Owed{Effect: f.ID, Claim: f.Owe.Claim, Task: f.Owe.Task, Place: f.Owe.Place, Role: f.Owe.Role, Entry: f.Owe.Entry})
	}
	return owed
}

// timeOf is t as runner time, 0 for the zero time.
func timeOf(t time.Time) core.Time {
	if t.IsZero() {
		return 0
	}
	return core.Time(t.UnixMilli())
}

// clockOf is runner time t as a moment, the zero time for 0.
func clockOf(t core.Time) time.Time {
	if t == 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(t)).UTC()
}
