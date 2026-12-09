package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ReportedPlace is the place of a task that the owner's report of step names (complete_step's
// step): the step at that place, from 1, and the retro for 0. The route refuses a negative step
// before it asks.
func ReportedPlace(position int) TaskPlace {
	if position == 0 {
		return TaskPlace{Kind: PlaceRetro}
	}
	return TaskPlace{Kind: PlaceStep, Position: position}
}

// OwnerWorksPlace says whether the owner does place of a task on steps: the role the one rule of who
// works a place names there (PlaceRoleAt) is the architect's, by the plan rows of the run, never by
// the claim an older run of the place was started under. The owner's report fence
// (workflow's ownerOfStep), the text of a task's standing (workflow's standingText) and a stop at
// the owner's step (workflow's stoppedAtOwnerStep) read it.
func OwnerWorksPlace(steps []PlanStep, place TaskPlace) bool {
	return PlaceRoleAt(steps, place) == claim.RoleArchitect
}

// ReportRole is the role the work at place of a task on steps is reported as: the role of the step
// at that place (StepOfPlace), the implementer at a retro that has no implementation step to name
// it, and "" for a place that is neither. It is the role of the work, not of the claim that does
// it: a step of the key owner reports as its step's role from the owner's architect claim.
func ReportRole(steps []PlanStep, place TaskPlace) claim.Role {
	if step, ok := StepOfPlace(steps, place); ok {
		return claim.Role(step.Role)
	}
	if place.Kind == PlaceRetro {
		return claim.RoleImplementer
	}
	return ""
}

// NotTheOwner is the sentence of NOT_THE_OWNER, the refusal of a report of a step of issue's task
// whose key is owner from by, a claim that is not the owner's, owner (OwnerClaim): the steps of the
// key owner are the issue's own architect's, and an architect above the issue reports none of them.
// The route complete_step and the workflow's check of the report under the fact's lock both write
// it.
func NotTheOwner(issue string, owner, by claim.Token) string {
	return fmt.Sprintf("%s is owned by %s, not %s: only its own owner reports its steps; nothing was recorded", issue, owner, by)
}

// RetroStepRun is the newest run of the retro of issue's run generation (step_starts of the kind
// retro), and whether one started: the actual task and attempt the retro of the run that owes it was
// started as, which a later plan or a later start of a task of the same name never replaces. A run
// owes one retro, but a release before can replace a task by a task of another id at the same place
// and count (Verification p7-no-pull-request, round 27), so the retro of each task is read: the open
// one where one is open, the run's one retro, else the one that started last. Two open retros of one
// run is an error.
func (s *Postgres) RetroStepRun(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (Run, bool, error) {
	runs, err := queryRuns(ctx, tx, `select distinct on (task) `+runColumns+` from step_starts
		where issue = $1 and generation = $2 and kind = 'retro' order by task, starts desc`,
		issue, int64(generation))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the retro step of %s run %d: %w", issue, generation, err)
	}
	if len(runs) == 0 {
		return Run{}, false, nil
	}
	chosen, open := runs[0], 0
	for _, run := range runs {
		if run.Mark == RunOpen {
			chosen, open = run, open+1
		}
	}
	if open > 1 {
		return Run{}, false, fmt.Errorf("%s run %d has open retro steps on two tasks", issue, generation)
	}
	if open == 0 {
		for _, run := range runs[1:] {
			if run.StartedAt.After(chosen.StartedAt) {
				chosen = run
			}
		}
	}
	return chosen, true, nil
}
