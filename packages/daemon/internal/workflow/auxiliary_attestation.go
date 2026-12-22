package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// StartAuxiliaryStep opens the requested ordinal without changing the task's standing or report.
func (e *Engine) StartAuxiliaryStep(ctx context.Context, tx pgx.Tx, issue record.Issue, place record.StepPlace, role claim.Role,
	worker claim.Token, entry int64, read record.AuxiliaryRead, owed record.ObligationRef, generation uint64) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, place.Task)
	if err != nil {
		return false, err
	}
	at := place.TaskPlace()
	step, ok := s.walk.stepAt(at)
	if !ok || !record.AttestingStep(step) || record.PlaceRole(at.Kind, step) != role {
		return false, fmt.Errorf("start an extra attestation of %s: task %s has no %s step at %d", issue.Key, place.Task, role, place.Place)
	}
	from := s.standsAt()
	s.walk.Place, s.walk.State, s.walk.Wait = at, record.TaskRunning, record.StepWaitNone
	if why, named, lost := s.walk.lostWork(at, e.cfg.Deployment); lost {
		return false, e.refuseLostStart(ctx, tx, issue, place.Task, s, why, named, owed, generation)
	}
	stepRun, ok := stepAt(s.walk, issue, placeNamed(at, s.workPhase()))
	if !ok {
		return false, fmt.Errorf("start an extra attestation of %s: task %s step %d has no run place", issue.Key, place.Task, place.Place)
	}
	var task strings.Builder
	fmt.Fprintf(&task, "Repeat step %d of task %s (issue %s). Read only these input commits:\n", place.Place, place.Task, issue.Key)
	for _, id := range slices.Sorted(maps.Keys(read.Inputs)) {
		fmt.Fprintf(&task, "- %s at %s\n", id, read.Inputs[id])
	}
	fmt.Fprintf(&task, "Report pass or fail for this run at commit %s. If it fails, name the inputs that failed. Do not change the task's branch.", read.Head)
	work := task.String()
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return false, err
	}
	if err := e.startStepRun(ctx, tx, &s, stepRun, worker, record.RunEntry{Entry: entry, Task: work, Given: work,
		GivenPull: pull.snapshot(), From: from}, pull, &read); err != nil {
		return false, err
	}
	return true, e.queueAuxiliaryStart(ctx, tx, s, role, worker, work, entry, owedStartMarks(owed, generation))
}

func (e *Engine) queueAuxiliaryStart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role,
	worker claim.Token, task string, entry int64, marks startMarks) error {
	marks.roundNamed = true
	start := startRequest(s, role, worker, task, entry, marks)
	start.Auxiliary = true
	return startOrOwe(ctx, tx, e.store, e.cfg.SlotRule, s.issue, start, e.now(), reassertion, s.plan)
}

// EndAuxiliaryStep records a result against the run that read it, not the phase's report row.
func (e *Engine) EndAuxiliaryStep(ctx context.Context, tx pgx.Tx, run record.Run, result, report, commit string) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	if commit == "" {
		commit = run.AuxiliaryRead.Head
	}
	ended, err := e.endRun(ctx, tx, run, StepEnd{Result: StepResult(result), Report: report, Commit: commit}, func(run record.Run) record.StepRecord {
		return run.Kept
	})
	if ended {
		runs.endedRuns[run.Ref.Issue()] = true
	}
	return err
}
