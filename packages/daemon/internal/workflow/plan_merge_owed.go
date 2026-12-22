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
// core's loader refuses a task that merges and stands passed, so every such task is staged first,
// before anything reads the plan's state through the core (stageOwedMerge). Each then goes through
// its merge's gate, as the engine's own move into a merge does (mergeAttested, the core's
// MergeGateJudgement; a plan that does not attest has no gate). Where the gate is open, the task
// moves to its merge, running, keeping its passed head, and its merger starts there on the task's
// own pull request (start); no step of it runs again. The core decides the start, as it decides
// each start the engine makes: it owes it, or holds it while the merger's agent works another
// merge. Where the gate is not open, the task waits at it, its head read queued where the gate
// needs one, and the core's settle moves it into its merge once what the gate reads stands. A run
// with no plan rows, an issue out of the workflow and a run whose work has not started take no
// merge here: no task of theirs passed its steps under before.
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
	// owedMerge is a task whose merge the version owes, the phase it stood at when the version was
	// taken, which its merger's start waits from, and the head its steps passed.
	type owedMerge struct {
		task, passedHead string
		from             phase.Phase
	}
	var owed []owedMerge
	for _, row := range stored.Tasks {
		if !row.State.StepsPassed() || row.Place.Kind != record.PlaceStep || before.MergesTask(row.Task) || !stored.MergesTask(row.Task) {
			continue
		}
		s, ok := scopeOn(*issue, stored, row.Task)
		if !ok {
			continue
		}
		if _, ok := s.walk.PlaceOf(phase.Merging); !ok {
			return fmt.Errorf("owe the merge of task %s of %s: its line %v holds no merge", row.Task, issue.Key, s.walk.Line)
		}
		owed = append(owed, owedMerge{task: row.Task, passedHead: row.PassedHead, from: s.placedAt()})
	}
	reread := func() error {
		if issue, err = e.store.Issue(ctx, tx, key); err != nil || issue == nil {
			return err
		}
		stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		return err
	}
	for _, o := range owed {
		s, _ := scopeOn(*issue, stored, o.task)
		if err := e.stageOwedMerge(ctx, tx, &s); err != nil {
			return err
		}
		if err := reread(); err != nil || issue == nil || stored == nil {
			return err
		}
	}
	for _, o := range owed {
		s, ok := scopeOn(*issue, stored, o.task)
		if !ok {
			continue
		}
		open, err := e.mergeAttested(ctx, tx, &s)
		if err != nil {
			return err
		}
		if !open {
			e.logOnCommit(ctx, "workflow: a version of the plan owes the merge of a task that passed its steps, which waits at its merge's gate",
				"issue", issue.Key, "task", o.task, "version", version)
			if _, err := e.putScope(ctx, tx, &s); err != nil {
				return err
			}
		} else {
			if s.walk.Place.Kind != record.PlaceMerge {
				place, _ := s.walk.PlaceOf(phase.Merging)
				if err := e.moveTask(ctx, tx, &s, phase.Merging, place, record.TaskRunning); err != nil {
					return err
				}
			}
			reason := fmt.Sprintf("version %d of the plan makes task %s merge by itself, and its work, which passed its steps, has not merged", version, o.task)
			e.logOnCommit(ctx, "workflow: a version of the plan owes the merge of a task that passed its steps", "issue", issue.Key,
				"task", o.task, "version", version, "passedHead", o.passedHead)
			if err := e.start(ctx, tx, s, claim.RoleMerger, record.WaitedStart{StepWaitFrom: o.from, StartReason: reason}, taskPull{}); err != nil {
				return err
			}
		}
		if err := reread(); err != nil || issue == nil || stored == nil {
			return err
		}
	}
	return nil
}

// stageOwedMerge stands s's task, which passed its steps and which a version makes merge by itself,
// where the engine stands a task that merges once its last step passes, so the core's loader reads
// no task that merges stored passed: on a plan that attests, at its merge's gate, running at its
// last step and waiting for its attestation (record.StepWaitAttestation, core/workflow's
// WaitsAtMergeGate), for the gate to judge (mergeAttested); on one that does not, which has no gate,
// at its merge, running.
func (e *Engine) stageOwedMerge(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	if s.plan == nil || !s.plan.TaskAttestations {
		place, _ := s.walk.PlaceOf(phase.Merging)
		return e.moveTask(ctx, tx, s, phase.Merging, place, record.TaskRunning)
	}
	if err := e.moveTask(ctx, tx, s, record.PhaseAt(s.walk.Line, s.walk.Place, record.TaskRunning), s.walk.Place, record.TaskRunning); err != nil {
		return err
	}
	since := e.now()
	return e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitAttestation, &since)
}
