package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RoleRowAt is role's row among rows where task, a task of an issue's plan, stands, the place in
// the task of the role's row (PhaseRow.StepPlace; 0 for RowOfTheTask), and how it was found
// (RowFound). The task stands at at on steps, and its issue stands in standsIn (StandsAt). It is
// the one rule of the row of a role where a task stands: the row every reader with a walk reads
// and writes back, and the row a step's entry raises, so a read, a write and an entry of a role
// land on one row. An issue with no plan rows has no task: its reader reads the role's one row
// (NoPlanRowsRowOf). The zero TaskID names no task, and answers no step's row: the zero row
// stamped with role (TaskRowOf).
//
// The phases table keys a row by its issue, its role and the step it runs (StepTask, StepPlace),
// so each step a role runs keeps a row of its own, and the implementer's retro keeps one beside
// its step's. The task stands at at, or, for a task at no act, at the place of standsIn on the
// task's line (PlaceOn on Line(steps, merges)), the zero place where the line holds no such phase.
// The row is the row of one of the role's places in the task (rolePlace): its step there where the
// step there is the role's; else its latest place before it, with the retro (implementer) and the
// merge (merger) standing after every step where merges is true; else its first place after it, so a read or a
// write before the role's first step reaches the row of that step, which that step's entry then
// raises. That row is the row the step's runs wrote (RowOfTheStep); else, where it does not stand
// yet, the role's row of no step (RowOfNoStep), which stands for the step's row until the step's
// entry moves it to the step (Store.MovePhaseToStep); else the zero row stamped with role, task and
// that place (NoRowOfTheStep), which a caller that writes it back writes as that row. Where the
// task gives the role no place, as after a later version of the plan took its step away, it is
// the role's latest row in the task (TaskRowOf, RowOfTheTask), on the step that row names; where
// the role has no row in the task, its row of no step, which stands for every row of the role
// until a step's own row stands, as it does for a step's (StepRowOf); and the zero row stamped
// with role and task, at place 0, where the role has neither; never a row of another task's step.
// An entry raises that row on the step it names (workflow's stepRunRow), which leaves it the
// role's latest row in the task, or its row of no step while it has none there, and a write
// writes it back on its own key, so the next read, write and entry of such a role read that row
// again: every read, write and entry of the role in the task lands on one row.
func RoleRowAt(rows []PhaseRow, role claim.Role, task TaskID, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (row PhaseRow, place int, found RowFound) {
	if task.id == "" {
		return TaskRowOf(rows, role, task), 0, RowOfTheTask
	}
	if at.Kind == "" {
		at, _ = PlaceOn(Line(steps, merges), standsIn)
	}
	place, ok := rolePlace(role, at, steps, merges)
	if !ok {
		return TaskRowOf(rows, role, task), 0, RowOfTheTask
	}
	row, found = StepRowOf(rows, role, task, place)
	return row, place, found
}

// PhaseRowAt is role's row among rows where task of an issue's plan stands (RoleRowAt): at at on
// steps, its issue standing in standsIn. A reader that knows the place of the step it reads reads
// that step's row (StepRowOf). A reader with no walk reads the role's latest row in the task its
// decision is about (TaskRowOf), which is this row while the role works where the task stands,
// and need not be after the task moves on: a move back out of the retro to a step of another role
// leaves the implementer's row here at its own step before it, and its latest row in the task at
// the retro. An issue with no plan rows reads NoPlanRowsRowOf.
func PhaseRowAt(rows []PhaseRow, role claim.Role, task TaskID, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) PhaseRow {
	row, _, _ := RoleRowAt(rows, role, task, at, steps, merges, standsIn)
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
	// RowOfTheTask is the role's latest row in the task (TaskRowOf), on the step that row names;
	// else the role's row of no step; else the zero row stamped with the role and the task: the row
	// of a role the task gives no place (RoleRowAt).
	RowOfTheTask
	// RowOfNoPlanRows is the role's one row of a run with no plan rows (NoPlanRowsRowOf), of no
	// step, which a reader with a walk of such a run reads (workflow's roleRowIn).
	RowOfNoPlanRows
)

// StepRowOf is role's row among rows of the step at place of task (place 0 for the retro and the
// merge), and how it was found (RowFound): the row the step's runs wrote; else the role's row of
// no step, which stands for the step's row until the step's own row stands; else the zero row
// stamped with role, task and place. It is the lookup of the row of a step whose place is known;
// the start's list of the tasks handed off with no pull request, which reads each task's
// implementer's step's row among many issues' rows, states the same rule in SQL
// (handedOffTasksSQL), so a change of the rule changes StepRowOf and handedOffTasksSQL together.
// The zero TaskID names no task and so no step: it answers the zero row stamped with role and
// place (NoRowOfTheStep), never a row of no step.
func StepRowOf(rows []PhaseRow, role claim.Role, task TaskID, place int) (PhaseRow, RowFound) {
	if task.id == "" {
		return PhaseRow{Role: role, StepPlace: place}, NoRowOfTheStep
	}
	noStep := -1
	for i, row := range rows {
		switch {
		case row.Role != role:
		case row.StepTask == task.id && row.StepPlace == place:
			return row, RowOfTheStep
		case row.StepTask == "" && row.StepPlace == 0 && noStep < 0:
			noStep = i
		}
	}
	if noStep >= 0 {
		return rows[noStep], RowOfNoStep
	}
	return PhaseRow{Role: role, StepTask: task.id, StepPlace: place}, NoRowOfTheStep
}

// TaskRowOf is role's latest row among rows in task: of the role's rows whose step is a step of
// task (PhaseRow.StepTask), the one with the highest entry, and of rows level on one entry, which
// only a release before that rule wrote, the later step (rowAbove). Where the role has no row in
// task it is the role's row of no step (StepTask "", StepPlace 0), a row a new generation cleared
// or the release before wrote, which stands for every row of the role until a step's own row
// stands, as it stands for a step's (StepRowOf): a step's entry moves it to that step
// (Store.MovePhaseToStep). Where the role has neither it is the zero row stamped with role and
// task. Each start of a step raises its entry above every row of its role (workflow's enter), so
// it is the row of the step of task the role works now or worked last, whatever another task's
// step of the role started since. It is the reader of a task's step that knows the task and not
// the place: a start that names its plan task, a scope with no walk of the place, and the row of a
// role the task gives no place (RoleRowAt). The zero TaskID names no task, which reads the zero
// row stamped with role, never a row of no step.
func TaskRowOf(rows []PhaseRow, role claim.Role, task TaskID) PhaseRow {
	if task.id == "" {
		return PhaseRow{Role: role}
	}
	latest, noStep := -1, -1
	for i := range rows {
		switch {
		case rows[i].Role != role:
		case rows[i].StepTask == task.id:
			if latest < 0 || rowAbove(&rows[i], &rows[latest]) {
				latest = i
			}
		case rows[i].StepTask == "" && rows[i].StepPlace == 0 && noStep < 0:
			noStep = i
		}
	}
	switch {
	case latest >= 0:
		return rows[latest]
	case noStep >= 0:
		return rows[noStep]
	}
	return PhaseRow{Role: role, StepTask: task.id}
}

// NoPlanRowsRowOf is role's one row among rows, the phases rows of an issue whose run has no plan
// rows: such a run runs no step of a plan, so each role keeps one row, of no step, which every
// read, write and entry of the role reads (workflow's roleRowIn and enter). Where rows hold several
// of the role, as the rows a run with plan rows left before a new generation folded them
// (Store.ClearGeneration) can, it is the one with the highest entry, the row the fold keeps
// (latestRowOf); the zero row stamped with role where rows hold none. A run with plan rows reads a
// task's row (TaskRowOf, StepRowOf, RoleRowAt) instead.
func NoPlanRowsRowOf(rows []PhaseRow, role claim.Role) PhaseRow {
	return latestRowOf(rows, role)
}

// ArchitectRowOf is the architect's row among rows, an issue's phases rows: the architect works no
// step of the issue's plan (workflow's EnterArchitect raises no step's entry), so it keeps one row,
// of no step, which holds the entry it was handed; the zero row stamped with the architect's role
// where rows hold none, a child whose own architect no start hands an entry. Of several, which no
// writer leaves, it is the one with the highest entry (latestRowOf).
func ArchitectRowOf(rows []PhaseRow) PhaseRow {
	return latestRowOf(rows, claim.RoleArchitect)
}

// RowNamingNoTask is role's row among rows, an issue's phases rows, for work of role that names no
// plan task: the role's latest row, the row the role's last entry raised (latestRowOf), whatever
// step it runs; the zero row stamped with role where rows hold none. Its readers each hold work that
// names no task: the outbox's entry fence and the first phase's gate of a start with no plan task
// (the daemon outbox's startRow, firstPhaseStart), the round sentences of a reviewer's start with
// no plan task (workflow.ReviewerTask), and the per-issue read of a pull request that names no task
// (the daemon's issueRecord, for the merge-state ladder), whose task judgedTask reads off the row's
// step, the reviewer's row a conflicting head's read weighs for a pull request of no task (the
// daemon's conflictingReviewNeedsRollup), and the owed answer of a claim whose work names no task of
// its plan (api's completionPosition.roleRow, noStep). That is right for each writer of such work:
//   - a start of a run with no plan rows (workflow's startRequest, whose TaskScope.pullRequestTask
//     is "" for such a run), and every read of such an issue, whose role keeps one row
//     (NoPlanRowsRowOf);
//   - a start an earlier release queued before starts named their plan task (a start row with no
//     planTask), since no release that queued one registered a plan of several tasks
//     (plan.Supported), so every row of its role stands in its run's one task and the latest of them
//     is the row of the step it started;
//   - a read of a plan of one task, all of whose rows stand in that task.
//
// Work that names its plan task reads that task's row (TaskRowOf, StepRowOf). A read of a plan of
// several tasks that names none, the merge-state ladder's, reads the task of the implementer's
// latest step, which is the task its last start was of.
func RowNamingNoTask(rows []PhaseRow, role claim.Role) PhaseRow {
	return latestRowOf(rows, role)
}

// latestRowOf is role's row with the highest entry among rows, of rows level on one entry the later
// step (rowAbove), and the zero row stamped with role where rows hold none: the rule of the three
// readers of a role's row whose work names no task (NoPlanRowsRowOf, ArchitectRowOf,
// RowNamingNoTask). The statements that fold a role's rows into one on a new generation state the
// same order (phaseRowNowOrder), so a change of the rule changes rowAbove and phaseRowNowOrder
// together.
func latestRowOf(rows []PhaseRow, role claim.Role) PhaseRow {
	latest := -1
	for i := range rows {
		if rows[i].Role == role && (latest < 0 || rowAbove(&rows[i], &rows[latest])) {
			latest = i
		}
	}
	if latest < 0 {
		return PhaseRow{Role: role}
	}
	return rows[latest]
}

// RoleEntryNow is the highest entry among role's rows, 0 where rows hold no row of role: the entry
// the role's one claim was handed last, or is owed, whatever task's step that entry raised. One
// claim serves each role of an issue (claim.NewToken), and each step's start raises its entry above
// every row of its role, so this is the number a comparison of that claim reads: the entry the
// claim was last given (supervise.Claim.GivenEntry) is behind it exactly while a start of the role
// is owed, as the news reconcile's holder reads it (ReadOwedHolders, NewsClaimTakes). It gives no
// row, so no step's task, place or claim can be read from it.
func RoleEntryNow(rows []PhaseRow, role claim.Role) int64 {
	var entry int64
	for i := range rows {
		if rows[i].Role == role {
			entry = max(entry, rows[i].Entry)
		}
	}
	return entry
}

// rolePlace is role's place nearest at (nearest), in line order, among its places in a task whose
// steps are steps: its steps, and where merges is true the retro, the implementer's
// (phase.RoleFor), and the merge, the merger's; from 1 for a step, 0 for the retro and the merge
// (PhaseRow.StepPlace). ok is false, and the place 0, where the task gives the role no place.
func rolePlace(role claim.Role, at TaskPlace, steps []PlanStep, merges bool) (int, bool) {
	near := nearest{rank: at.Rank()}
	for _, step := range steps {
		if claim.Role(step.Role) == role {
			near.see(TaskPlace{Kind: PlaceStep, Position: step.Position})
		}
	}
	if merges {
		if role == phase.RoleFor(phase.Retro) {
			near.see(TaskPlace{Kind: PlaceRetro})
		}
		if role == phase.RoleFor(phase.Merging) {
			near.see(TaskPlace{Kind: PlaceMerge})
		}
	}
	return near.place.Position, near.ok
}
