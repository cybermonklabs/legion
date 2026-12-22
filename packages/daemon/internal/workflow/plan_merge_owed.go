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
// merge goes through the merge's gate first, as the engine's own move into a merge does
// (gateOwedMerge). Where the gate is open, the task moves to its merge, running (moveTask), keeping
// its passed head, and its merger starts there on the task's own pull request (start); no step of it
// runs again. The core decides the start, as it decides each start the engine makes: it owes it, or
// holds it while the merger's agent works another merge. Where the gate is not open, the task waits
// at it, and the core's settle moves it into its merge once what the gate reads stands. It runs
// before anything reads the plan's state through the core, whose loader refuses a task that merges
// and stands passed. A run with no plan rows, an issue out of the workflow and a run whose work has
// not started take no merge here: no task of theirs passed its steps under before.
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
		open, err := e.gateOwedMerge(ctx, tx, &s)
		if err != nil {
			return err
		}
		if !open {
			e.logOnCommit(ctx, "workflow: a version of the plan owes the merge of a task that passed its steps, which waits at its merge's gate",
				"issue", issue.Key, "task", row.Task, "version", version)
			if issue, err = e.store.Issue(ctx, tx, key); err != nil || issue == nil {
				return err
			}
			if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil || stored == nil {
				return err
			}
			continue
		}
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

// gateOwedMerge asks the merge's gate of s's task, which passed its steps and which a version makes
// merge by itself, as the engine's own move into a merge asks it once the task's last step passes
// (mergeAttested, the core's MergeGateJudgement), and answers whether it is open. A plan that does
// not attest has no gate. On one that attests, the task first stands where the engine stands a task
// that merges at its gate: running at its last step, waiting for its attestation
// (record.StepWaitAttestation, core/workflow's WaitsAtMergeGate). The gate queues the read of its
// head where it needs one, and where it is not open the task stays there, its issue written where
// its tasks put it (putScope).
func (e *Engine) gateOwedMerge(ctx context.Context, tx pgx.Tx, s *TaskScope) (bool, error) {
	if s.plan == nil || !s.plan.TaskAttestations {
		return true, nil
	}
	if err := e.moveTask(ctx, tx, s, record.PhaseAt(s.walk.Line, s.walk.Place, record.TaskRunning), s.walk.Place, record.TaskRunning); err != nil {
		return false, err
	}
	since := e.now()
	if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitAttestation, &since); err != nil {
		return false, err
	}
	s.walk.Wait, s.walk.WaitSince = record.StepWaitAttestation, &since
	open, err := e.mergeAttested(ctx, tx, s)
	if err != nil || open {
		return open, err
	}
	_, err = e.putScope(ctx, tx, s)
	return false, err
}
