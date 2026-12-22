package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// keepStartedBases keeps, on each task of the issue keyed key that had started under before (the
// plan in force when the owner gave the version), runs or is held or passed its steps, and that the
// version keeps, the base it started on (before's BaseOf) where the version moves its base
// (record.Store.KeepStartedBase): the task's pull request was opened against that base, and its
// implementer's completion is held to it (api's handoffPosition). A change of whether the task or a
// task it needs merges moves a base this way. A task that waits takes the new base at its start.
func (e *Engine) keepStartedBases(ctx context.Context, tx pgx.Tx, key string, before *record.StoredPlan) error {
	if before == nil {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	after, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || after == nil {
		return err
	}
	for _, was := range before.Tasks {
		if !was.Place.Started() || !(was.State.RunningOrHeld() || was.State == record.TaskPassed) {
			continue
		}
		now, ok := after.TaskOf(was.Task)
		if !ok {
			continue
		}
		started, err := before.BaseOf(*issue, was.Task)
		if err != nil {
			return err
		}
		moved, err := after.BaseOf(*issue, was.Task)
		if err != nil {
			return err
		}
		if started == moved {
			continue
		}
		if err := e.store.KeepStartedBase(ctx, tx, now.ID, started); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a started task keeps the base it started on, which a version of the plan moves", "issue", issue.Key,
			"task", was.Task, "startedBase", started, "planBase", moved)
	}
	return nil
}

// oweVersionMerges takes each task that version, written over before (the plan in force when the
// owner gave it), makes merge by itself, that did not merge by itself under before, and that had
// passed its own steps (passed or done) at a step: its work never merged, so its merge is owed. The
// task moves to its merge, running (moveTask), keeping its passed head, and its merger starts there
// on the task's own pull request (start); no step of it runs again. The core decides the start, as
// it decides each start the engine makes: it owes it, or holds it while the merger's agent works
// another merge. It runs before anything reads the plan's state through the core, whose loader
// refuses a task that merges and stands passed. A run with no plan rows, an issue out of the
// workflow and a run whose work has not started take no merge here: no task of theirs passed its
// steps under before.
func (e *Engine) oweVersionMerges(ctx context.Context, tx pgx.Tx, key string, before *record.StoredPlan, version int) error {
	if before == nil {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	for _, row := range stored.Tasks {
		if !row.State.StepsPassed() || row.Place.Kind != record.PlaceStep || before.MergesTask(row.Task) || !stored.MergesTask(row.Task) {
			continue
		}
		s, ok := scopeOn(*issue, stored, row.Task)
		if !ok {
			continue
		}
		place, ok := s.walk.PlaceOf(phase.Merging)
		if !ok {
			return fmt.Errorf("owe the merge of task %s of %s: its line %v holds no merge", row.Task, issue.Key, s.walk.Line)
		}
		from := s.placedAt()
		if err := e.moveTask(ctx, tx, &s, phase.Merging, place, record.TaskRunning); err != nil {
			return err
		}
		reason := fmt.Sprintf("version %d of the plan makes task %s merge by itself, and its work, which passed its steps, has not merged", version, row.Task)
		e.logOnCommit(ctx, "workflow: a version of the plan owes the merge of a task that passed its steps", "issue", issue.Key,
			"task", row.Task, "version", version, "passedHead", row.PassedHead)
		if err := e.start(ctx, tx, s, claim.RoleMerger, record.WaitedStart{StepWaitFrom: from, StartReason: reason}, taskPull{}); err != nil {
			return err
		}
		if issue, err = e.store.Issue(ctx, tx, key); err != nil || issue == nil {
			return err
		}
		if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil || stored == nil {
			return err
		}
	}
	return nil
}
