package record

import (
	"slices"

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
// It is the one reading of a role's row where the task stands on a known walk: the engine's
// (workflow's phaseRowOn) and the completion route's (api's roleRow). A reader that knows the
// place of the step it reads reads that step's row (StepRowOf). A reader with no walk reads
// PhaseRowOf, the row with the highest entry, which is this row at where the task stands while the
// role works there or worked there last, since a step's entry rises above every row of its role.
func PhaseRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep) PhaseRow {
	if task == "" {
		return PhaseRowOf(rows, role)
	}
	place, ok := rolePlace(role, at, steps)
	if !ok {
		if i := PhaseRowIndex(rows, role); i >= 0 {
			return rows[i]
		}
		// The role has no row, so no row of its step or of no step stands either (StepRowOf).
		return PhaseRow{Role: role, StepTask: task}
	}
	row, _ := StepRowOf(rows, role, task, place)
	return row
}

// RowFound is how StepRowOf found a role's row of a step.
type RowFound int

const (
	// RowOfTheStep is the row the step's runs wrote.
	RowOfTheStep RowFound = iota
	// RowOfNoStep is the role's row of no step (StepTask "", StepPlace 0), a row a new generation
	// cleared or the release before wrote, which was the role's one row and so is the step's.
	RowOfNoStep
	// NoRowOfTheStep is neither: the zero row stamped with the role, the task and the place.
	NoRowOfTheStep
)

// StepRowOf is role's row among rows of the step at place of task (place 0 for the retro, the
// merge and a role the task gives no place), and how it was found (RowFound): the row the step's
// runs wrote; else the role's row of no step; else the zero row stamped with role, task and place.
// It is the one lookup of a step's row: where a role's row is read (PhaseRowAt); where a step's
// entry raises it (workflow's stepRunRow), which moves a row of no step to the step and starts a
// step's first row from the role's row now; and where a reader knows the place of the step whose
// report it reads, the report of each step before a running one (workflow's reportsBefore) and of
// a held parent's last step (workflow's StartHeldRetro).
func StepRowOf(rows []PhaseRow, role claim.Role, task string, place int) (PhaseRow, RowFound) {
	noStep := -1
	for i, row := range rows {
		switch {
		case row.Role != role:
		case row.StepTask == task && row.StepPlace == place:
			return row, RowOfTheStep
		case row.StepTask == "" && row.StepPlace == 0 && noStep < 0:
			noStep = i
		}
	}
	if noStep >= 0 {
		return rows[noStep], RowOfNoStep
	}
	return PhaseRow{Role: role, StepTask: task, StepPlace: place}, NoRowOfTheStep
}

// rolePlace is the place (PhaseRow.StepPlace) of the row of role PhaseRowAt reads at at, on a
// task whose steps are steps: role's place nearest at (nearest), in line order, among its steps,
// the retro, the implementer's (phase.RoleFor), and the merge, the merger's; from 1 for a step, 0
// for the retro and the merge. ok is false, and the place 0, where the task gives the role no
// place.
func rolePlace(role claim.Role, at TaskPlace, steps []PlanStep) (int, bool) {
	near := nearest{rank: at.Rank()}
	for _, step := range steps {
		if claim.Role(step.Role) == role {
			near.see(TaskPlace{Kind: PlaceStep, Position: step.Position})
		}
	}
	if role == phase.RoleFor(phase.Retro) {
		near.see(TaskPlace{Kind: PlaceRetro})
	}
	if role == phase.RoleFor(phase.Merging) {
		near.see(TaskPlace{Kind: PlaceMerge})
	}
	return near.place.Position, near.ok
}

// RowPlace is the place a role's row is read at (PhaseRowAt) for a task standing at at on line
// (Line), its issue standing in standsIn (StandsAt): at, or, for a task at no act, the place of
// standsIn on line (PlaceOnLine), the zero place where line holds no such phase. It is the one rule
// of that place, the engine's (workflow's Walk.rowRead) and the completion route's (api's
// handoffPosition).
func RowPlace(at TaskPlace, line []phase.Phase, standsIn phase.Phase) TaskPlace {
	if at.Kind == "" {
		at, _ = PlaceOnLine(line, standsIn)
	}
	return at
}

// PlaceOnLine is where a task on line (Line) stands while its issue stands in p: the step of the
// line that runs as p, at its place from 1, or the retro or the merge at place 0. A phase the line
// does not hold has no place.
func PlaceOnLine(line []phase.Phase, p phase.Phase) (TaskPlace, bool) {
	switch p {
	case phase.Retro:
		return TaskPlace{Kind: PlaceRetro}, true
	case phase.Merging:
		return TaskPlace{Kind: PlaceMerge}, true
	}
	if at := slices.Index(LineSteps(line), p); at >= 0 {
		return TaskPlace{Kind: PlaceStep, Position: at + 1}, true
	}
	return TaskPlace{}, false
}
