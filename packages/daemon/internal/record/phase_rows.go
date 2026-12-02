package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RoleRowAt is role's row among rows where the task of an issue stands, the place in the task of
// the role's row (PhaseRow.StepPlace; 0 for RowNow), and how it was found (RowFound). The task is
// task, "" for an issue with no plan rows; it stands at at on steps, and its issue stands in
// standsIn (StandsAt). It is the one rule of the row of a role where the task stands: the row
// every reader with a walk reads and writes back, and the row a step's entry raises, so a read, a
// write and an entry of a role land on one row.
//
// The phases table keys a row by its issue, its role and the step it runs (StepTask, StepPlace),
// so each step a role runs keeps a row of its own, and the implementer's retro keeps one beside
// its step's. The task stands at at, or, for a task at no act, at the place of standsIn on the
// task's line (PlaceOnLine on Line(steps)), the zero place where the line holds no such phase. The
// row is the row of one of the role's places in the task (rolePlace): its step there where the
// step there is the role's; else its latest place before it, the retro, the implementer's, and the
// merge, the merger's, standing after every step; else its first place after it, so a read or a
// write before the role's first step reaches the row of that step, which that step's entry then
// raises. That row is the row the step's runs wrote (RowOfTheStep); else, where it does not stand
// yet, the role's row of no step (RowOfNoStep), which stands for the step's row until the step's
// entry moves it to the step (Store.MovePhaseToStep); else the zero row stamped with role, task and
// that place (NoRowOfTheStep), which a caller that writes it back writes as that row. Where the
// task gives the role no place, as after a later version of the plan took its step away, and for
// every role of an issue with no plan rows, it is the role's row now (PhaseRowOf, RowNow), the row
// of the run it ran last, on the step that row names: the zero row of no step where the role has
// none. An entry raises that row on the step it names, so every read, write and entry of such a
// role lands on one row.
func RoleRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, standsIn phase.Phase) (row PhaseRow, place int, found RowFound) {
	if task == "" {
		return PhaseRowOf(rows, role), 0, RowNow
	}
	if at.Kind == "" {
		at, _ = PlaceOnLine(Line(steps), standsIn)
	}
	place, ok := rolePlace(role, at, steps)
	if !ok {
		return PhaseRowOf(rows, role), 0, RowNow
	}
	row, found = StepRowOf(rows, role, task, place)
	return row, place, found
}

// PhaseRowAt is role's row among rows where the task of an issue stands (RoleRowAt): task, at at
// on steps, its issue standing in standsIn. A reader that knows the place of the step it reads
// reads that step's row (StepRowOf). A reader with no walk reads PhaseRowOf, the row with the
// highest entry, the row the role's last entry raised, which is this row while the role works
// where the task stands, and need not be after the task moves on: a move back out of the retro to
// a step of another role leaves the implementer's row here at its own step before it, and its row
// now at the retro.
func PhaseRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, standsIn phase.Phase) PhaseRow {
	row, _, _ := RoleRowAt(rows, role, task, at, steps, standsIn)
	return row
}

// RowFound is how a role's row was found (RoleRowAt, StepRowOf).
type RowFound int

const (
	// RowOfTheStep is the row the step's runs wrote.
	RowOfTheStep RowFound = iota
	// RowOfNoStep is the role's row of no step (StepTask "", StepPlace 0), a row a new generation
	// cleared or the release before wrote, which stands for the step's row until the step's own
	// row stands: the step's entry moves it to the step (Store.MovePhaseToStep).
	RowOfNoStep
	// NoRowOfTheStep is neither: the zero row stamped with the role, the task and the place.
	NoRowOfTheStep
	// RowNow is the role's row now (PhaseRowOf), on the step that row names, the zero row of no
	// step where the role has none: the row of a role the task gives no place, and of every role of
	// an issue with no plan rows.
	RowNow
)

// StepRowOf is role's row among rows of the step at place of task (place 0 for the retro and the
// merge), and how it was found (RowFound): the row the step's runs wrote; else the role's row of
// no step, which stands for the step's row until the step's own row stands; else the zero row
// stamped with role, task and place. It is the one lookup of the row of a step whose place is
// known.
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

// rolePlace is role's place nearest at (nearest), in line order, among its places in a task whose
// steps are steps: its steps, the retro, the implementer's (phase.RoleFor), and the merge, the
// merger's; from 1 for a step, 0 for the retro and the merge (PhaseRow.StepPlace). ok is false,
// and the place 0, where the task gives the role no place.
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
