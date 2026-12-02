package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// PhaseRowAt is role's row among rows where the task of an issue with plan rows stands: task, at
// at, whose steps are steps. The phases table keys a row by its issue, its role and the step it
// runs (StepTask, StepPlace), so each step a role runs keeps a row of its own, and the
// implementer's retro keeps one beside its step's. The row read is the row of one of the role's
// places in the task: its step at at where the step there is the role's; else its latest place
// before at, the retro, the implementer's (phase.RoleFor), and the merge, the merger's, standing
// after every step; else its first place after at, so a read or a write before the role's first
// step reaches the row of that step, as the one row of a role did. Where the task gives the role no
// place, as after a later version of the plan took its step away, it is the role's row now
// (PhaseRowOf), the row of the run it ran last, and place 0 where the role has no row, so every
// read and write of such a role lands on one row. Where the row of the role's place does not stand
// yet, the role's row of no step (StepTask "", a row a new generation cleared or the release
// before wrote) is the role's row, as it was before a step was written on it, and the step's entry
// moves it to the step (workflow's enter). Where neither stands, it is the zero row stamped with
// role, task and that place, which a caller that writes it back writes as that row. For an issue
// with no plan rows (task ""), each role has one row, PhaseRowOf's.
//
// It is the one reading of a role's row where a walk is known: the engine's (workflow's phaseRow,
// enter and reportsBefore) and the completion route's (api's roleRow). A reader with no walk reads
// PhaseRowOf, the row with the highest entry, which is this row at where the task stands while the
// role works there or worked there last, since a step's entry rises above every row of its role.
func PhaseRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep) PhaseRow {
	if task == "" {
		return PhaseRowOf(rows, role)
	}
	place, ok := rolePlace(role, at, steps)
	if i := PhaseRowIndex(rows, role); !ok && i >= 0 {
		return rows[i]
	}
	row, _ := StepRowOf(rows, role, task, place)
	return row
}

// RowFound is how StepRowOf found a role's row of a step.
type RowFound int

const (
	// RowOfTheStep is the row the step's runs wrote.
	RowOfTheStep RowFound = iota
	// RowOfNoStep is the role's row of no step (StepTask ""), a row a new generation cleared or the
	// release before wrote, which was the role's one row and so is the step's.
	RowOfNoStep
	// NoRowOfTheStep is neither: the zero row stamped with the role, the task and the place.
	NoRowOfTheStep
)

// StepRowOf is role's row among rows of the step at place of task (place 0 for the retro, the
// merge and a role the task gives no place), and how it was found (RowFound): the row the step's
// runs wrote; else the role's row of no step; else the zero row stamped with role, task and place.
// It is the one lookup of a step's row: where a role's row is read (PhaseRowAt) and where a step's
// entry raises it (workflow's stepRunRow), which moves a row of no step to the step and starts a
// step's first row from the role's row now.
func StepRowOf(rows []PhaseRow, role claim.Role, task string, place int) (PhaseRow, RowFound) {
	noStep := -1
	for i, row := range rows {
		switch {
		case row.Role != role:
		case row.StepTask == task && row.StepPlace == place:
			return row, RowOfTheStep
		case row.StepTask == "" && noStep < 0:
			noStep = i
		}
	}
	if noStep >= 0 {
		return rows[noStep], RowOfNoStep
	}
	return PhaseRow{Role: role, StepTask: task, StepPlace: place}, NoRowOfTheStep
}

// rolePlace is the place (PhaseRow.StepPlace) of the row of role PhaseRowAt reads at at, on a
// task whose steps are steps: role's place nearest at (NearestPlace) among its steps, the retro,
// the implementer's (phase.RoleFor), and the merge, the merger's; from 1 for a step, 0 for the
// retro and the merge. ok is false, and the place 0, where the task gives the role no place.
func rolePlace(role claim.Role, at TaskPlace, steps []PlanStep) (int, bool) {
	var places []TaskPlace
	for _, step := range steps {
		if claim.Role(step.Role) == role {
			places = append(places, TaskPlace{Kind: PlaceStep, Position: step.Position})
		}
	}
	if role == phase.RoleFor(phase.Retro) {
		places = append(places, TaskPlace{Kind: PlaceRetro})
	}
	if role == phase.RoleFor(phase.Merging) {
		places = append(places, TaskPlace{Kind: PlaceMerge})
	}
	place, ok := NearestPlace(places, at)
	return place.Position, ok
}
