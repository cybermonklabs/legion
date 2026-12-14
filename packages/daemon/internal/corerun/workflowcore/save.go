package workflowcore

import (
	"context"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Save writes, in tx, what the step changed of issue subject's State: each row it wrote onto the
// role's phases row of that place; each task it moved, stopped or finished onto the task's plan
// row, after the end of the run of the place the task left, and the task's count of returns; the
// merger's completion in verifying, its receipt and the issue's owed completion, after which the
// issue's close is judged again (Engine.JudgeClose), as the engine's mergerCompleted does; the
// issue's movement; and, where a task moved, the issue through the engine's one writer of an issue
// (WriteIssue), which derives where the issue stands from its tasks.
//
// A run the step added is no write of Save's: the start that raises its entry writes it, the
// owe_task carrier (oweTask), since the run's row holds the task that carrier composes, and the
// step adds a run only beside the owe_task of its entry. Applied, Owed and LastEffect are what the
// runner keeps: the spent key, the kept owed effects and the last minted id.
func (c Core) Save(ctx context.Context, tx pgx.Tx, subject string, was, next workflow.State) error {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	if issue == nil {
		return fmt.Errorf("save the workflow state of %s: the record holds no such issue", subject)
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return err
	}
	lines := linesOf(stored)
	if err := c.saveRows(ctx, tx, issue.Key, lines, was.Rows, next.Rows); err != nil {
		return err
	}
	moved, err := c.saveTasks(ctx, tx, *issue, lines, was.Tasks, next)
	if err != nil {
		return err
	}
	completed := was.MergerOwed && !next.MergerOwed
	if completed {
		if err := c.mergerCompleted(ctx, tx, *issue, was.Rows, next); err != nil {
			return err
		}
		issue.MergerCompletionOwed = false
	}
	if next.MovedAt > was.MovedAt {
		if err := c.store.MarkIssueMoved(ctx, tx, issue.Key, clockOf(next.MovedAt)); err != nil {
			return err
		}
	}
	if !moved && !completed {
		return nil
	}
	if err := c.flow.WriteIssue(ctx, tx, *issue); err != nil {
		return err
	}
	if !completed {
		return nil
	}
	return c.flow.JudgeClose(ctx, tx, *issue)
}

// saveRows writes each row of next that is not in was as it stands onto its phases row: the
// role's row of the task and place, as the store keys it, a new one where the role has none
// there. It writes the fields the core holds and leaves the rest of the row, its counts and the
// review history among them, as they stand.
func (c Core) saveRows(ctx context.Context, tx pgx.Tx, issue string, lines []line, was, next []workflow.Row) error {
	var phases []record.PhaseRow
	for _, row := range next {
		if before, ok := rowIn(was, row.Task, row.Place, row.Role); ok && reflect.DeepEqual(before, row) {
			continue
		}
		l, ok := lineOf(lines, row.Task)
		if !ok {
			return fmt.Errorf("save the row of %s at place %d of task %s of %s: the plan holds no such task", row.Role, row.Place, row.Task, issue)
		}
		if phases == nil {
			var err error
			if phases, err = c.store.Phases(ctx, tx, issue); err != nil {
				return err
			}
		}
		task, place := l.rowKey(row.Place)
		written := record.PhaseRow{Issue: issue, Role: claim.Role(row.Role), StepTask: task, StepPlace: place}
		for _, stands := range phases {
			if stands.Role == written.Role && stands.StepTask == task && stands.StepPlace == place {
				written = stands
				break
			}
		}
		written.Claim, written.HandoffCommit, written.Verdict, written.Summary = claim.Token(row.Claim), row.Commit, row.Verdict, row.Summary
		written.HandoffRecord, written.HandoffVersion, written.CompletedAt = row.Record, int(row.Version), clockOf(row.Completed)
		written.HandoffReport, written.HandoffSession = row.Report, row.Session
		switch {
		case row.Decision.State == "" && row.Decision.Head == "":
			written.Decision = nil
		case written.Decision == nil || written.Decision.State != row.Decision.State || written.Decision.Head != row.Decision.Head:
			written.Decision = &record.ReviewDecision{State: row.Decision.State, Head: row.Decision.Head}
		}
		if err := c.store.PutPhase(ctx, tx, written); err != nil {
			return err
		}
	}
	return nil
}

// saveTasks writes each task of next that the step changed onto its plan row, and answers whether
// any moved. The task of a run with no plan rows has no row, and the step moves it nowhere.
func (c Core) saveTasks(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, was []workflow.Task, next workflow.State) (bool, error) {
	moved := false
	for _, task := range next.Tasks {
		before, _ := taskIn(was, task.ID)
		l, ok := lineOf(lines, task.ID)
		if !ok || !l.planned {
			continue
		}
		if task.Pass != before.Pass {
			counts, err := c.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, task.ID)
			if err != nil {
				return false, err
			}
			counts.Pass = int(task.Pass)
			if err := c.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task.ID, counts); err != nil {
				return false, err
			}
		}
		if task.At == before.At && task.State == before.State {
			continue
		}
		if err := c.endRun(ctx, tx, issue, l, before.At, next.Rows); err != nil {
			return false, err
		}
		var err error
		if task.State == workflow.TaskStopped {
			err = c.store.StopTask(ctx, tx, l.task.ID, task.StoppedReason)
		} else {
			err = c.store.MoveTask(ctx, tx, l.task.ID, l.taskPlace(task.At), recordState(task.State))
		}
		if err != nil {
			return false, err
		}
		moved = true
	}
	return moved, nil
}

// endRun ends the open run of the core's place at of l's task, which the task left, at the commit
// its role's row there reported: a start ends the run of the place its task leaves (the engine's
// settleStart), and the next start, the owe_task carrier's, opens the run of the next place.
func (c Core) endRun(ctx context.Context, tx pgx.Tx, issue record.Issue, l line, at int64, rows []workflow.Row) error {
	if at == 0 {
		return nil
	}
	place := l.taskPlace(at).StepPlace(l.task.Task)
	open, err := c.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for _, run := range open {
		if run.Ref.Generation() != issue.Generation || run.Ref.Place() != place {
			continue
		}
		row, _ := rowIn(rows, l.task.Task, at, string(run.Role))
		if _, _, err := c.store.EndRun(ctx, tx, run.Ref, row.Commit); err != nil {
			return err
		}
	}
	return nil
}

// mergerCompleted keeps the receipt of the merger's completion in verifying that cleared
// MergerOwed (record.MarkMergerCompletion): the merger's row the step wrote, at the entry of the
// merger's run there, as the engine's handoff keeps it.
func (c Core) mergerCompleted(ctx context.Context, tx pgx.Tx, issue record.Issue, was []workflow.Row, next workflow.State) error {
	for _, row := range next.Rows {
		if row.Role != string(claim.RoleMerger) {
			continue
		}
		if before, ok := rowIn(was, row.Task, row.Place, row.Role); ok && reflect.DeepEqual(before, row) {
			continue
		}
		var entry int64
		for _, run := range next.Runs {
			if run.Task == row.Task && run.Place == row.Place && run.Role == row.Role && run.Entry > entry {
				entry = run.Entry
			}
		}
		return record.MarkMergerCompletion(ctx, c.store, tx, issue.Key, claim.Token(row.Claim), row.Commit, issue.Generation, entry)
	}
	return fmt.Errorf("save the merger's completion of %s: the step cleared the owed completion and wrote no merger's row", issue.Key)
}

func rowIn(rows []workflow.Row, task string, place int64, role string) (workflow.Row, bool) {
	for _, row := range rows {
		if row.Task == task && row.Place == place && row.Role == role {
			return row, true
		}
	}
	return workflow.Row{}, false
}

func taskIn(tasks []workflow.Task, id string) (workflow.Task, bool) {
	for _, task := range tasks {
		if task.ID == id {
			return task, true
		}
	}
	return workflow.Task{}, false
}
