package record

import (
	"maps"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RoleRowAt is role's row among rows where the task of an issue stands, the place in the task of
// the role's row (PhaseRow.StepPlace; 0 for RowNow), and how it was found (RowFound). The task is
// task, "" for an issue with no plan rows; it stands at at on steps, and its issue stands in
// standsIn (StandsAt). It is the one rule of the row of a role where the task stands: the row
// every reader with a walk reads and writes back, and the row a step's entry selects and moves
// to the step, so a read, a write and an entry of a role use one row.
//
// The phases table keys a row by its issue, its role and the step it runs (StepTask, StepPlace),
// so each step a role runs keeps a row of its own, and the implementer's retro keeps one beside
// its step's. The task stands at at, or, for a task at no act, at the place of standsIn on the
// task's line (PlaceOn on Line(steps, merges)), the zero place where the line holds no such phase.
// The row is the row of one of the role's places in the task (rolePlace): its step there where the
// step there is the role's; else its latest place before it, with the retro (implementer) and the
// merge (merger) standing after every step where merges is true; else its first place after it,
// so a read or a write before the role's first step reaches the row that step's entry selects.
// That row is the row the step's runs wrote (RowOfTheStep); else, where it does not stand yet,
// the role's row of no step (RowOfNoStep), which stands for the step's row until the step's entry
// moves it to the step (Store.MovePhaseToStep); else the zero row stamped with role, task and
// that place (NoRowOfTheStep), which a caller that writes it back writes as that row. Where the
// task gives the role no place, as after a later version of the plan took its step away, and for
// every role of an issue with no plan rows, it is the role's row of no step (RowNow, StepTask ""
// and StepPlace 0), the one row each role of an issue with no plan rows keeps, and the zero row
// of no step where the role has none, so every read and write of such a role lands on one row.
// Such a role works no step of the task, so no entry is raised there (workflow's enter).
func RoleRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (row PhaseRow, place int, found RowFound) {
	placed, ok := roleTaskPlace(role, task, at, steps, merges, standsIn)
	if !ok {
		row = RoleRowOfNoStep(rows, role)
		return row, 0, RowNow
	}
	row, found = StepRowOf(rows, role, task, placed.Position)
	return row, placed.Position, found
}

// RunPlaceAt is the place of role's step where the task of an issue stands, by the rule of
// RoleRowAt (task, at at on steps, its issue standing in standsIn), as a run of that step names it
// (StepPlace: the task, the kind of step and its place, from 1 for a step, 0 for the retro of the
// implementer and the merge of the merger), and true: the place whose run raised the entry role
// stands on there (EntryRunAt). It is false where RoleRowAt reads the role's row of no step: the
// task gives the role no place, or the issue holds no plan rows (task "").
func RunPlaceAt(role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (StepPlace, bool) {
	placed, ok := roleTaskPlace(role, task, at, steps, merges, standsIn)
	if !ok {
		return StepPlace{}, false
	}
	return placed.StepPlace(task), true
}

// roleTaskPlace is role's place in task where the task stands (rolePlace, at at, or for a task at
// no act the place of standsIn on the task's line), and true; false for a task that gives the
// role no place and for no task.
func roleTaskPlace(role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (TaskPlace, bool) {
	if task == "" {
		return TaskPlace{}, false
	}
	if at.Kind == "" {
		at, _ = PlaceOn(Line(steps, merges), standsIn)
	}
	return rolePlace(role, at, steps, merges)
}

// PhaseRowAt is role's row among rows where the task of an issue stands (RoleRowAt): task, at at
// on steps, its issue standing in standsIn. A reader that knows the place of the step it reads
// reads that step's row (StepRowOf). A reader with no walk reads the row of the step of the role's
// run now (RoleRowNow), the row the role's last entry raised, which is this row while the role works
// where the task stands, and need not be after the task moves on: a move back out of the retro to
// a step of another role leaves the implementer's row here at its own step before it, and its row
// now at the retro.
func PhaseRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) PhaseRow {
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
	// RowNow is the role's row of no step (StepTask "", StepPlace 0), the zero row of no step where
	// the role has none: the row of a role the task gives no place, and of every role of an issue
	// with no plan rows, which keeps one row for each role.
	RowNow
)

// StepRowOf is role's row among rows of the step at place of task (place 0 for the retro and the
// merge), and how it was found (RowFound): the row the step's runs wrote; else the role's row of
// no step, which stands for the step's row until the step's own row stands; else the zero row
// stamped with role, task and place. It is the lookup of the row of a step whose place is known.
// The handed-off task reader instead requires the stored run and its step's own row.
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

// ReviewHistory copies row's review history before a caller changes its claim or entry. An empty
// map with a head is a legacy row: its stored worker read that head at its stored entry. No
// metadata about displaced agents can be recovered from such a row.
func ReviewHistory(project string, row PhaseRow) (map[claim.Token]ReviewRead, error) {
	if len(row.Reviews) != 0 || row.ReviewedHead == "" {
		return maps.Clone(row.Reviews), nil
	}
	agent, err := ClaimOrOwn(project, row.Issue, row.Role, row.Claim)
	if err != nil {
		return nil, err
	}
	return map[claim.Token]ReviewRead{agent: {Head: row.ReviewedHead, Entry: row.Entry}}, nil
}

// RecordReview records the current worker's head at row's current entry, retaining every other
// agent's head. The caller has already applied its review's head, entry, task and claim fences.
func RecordReview(project string, row *PhaseRow, head string) error {
	agent, err := ClaimOrOwn(project, row.Issue, row.Role, row.Claim)
	if err != nil {
		return err
	}
	history, err := ReviewHistory(project, *row)
	if err != nil {
		return err
	}
	if history == nil {
		history = make(map[claim.Token]ReviewRead, 1)
	}
	history[agent] = ReviewRead{Head: head, Entry: row.Entry}
	row.Reviews, row.ReviewedHead = history, head
	return nil
}

// LatestReview is agent's newest review on row's task and role, including row in place of its
// stored snapshot. Copying this record to a new place must keep its original entry.
func LatestReview(project string, rows []PhaseRow, row PhaseRow, agent claim.Token) (ReviewRead, error) {
	var newest ReviewRead
	err := reviewsOnTask(project, rows, row, func(token claim.Token, read ReviewRead) {
		if token == agent && (read.Entry > newest.Entry || newest.Head == "") {
			newest = read
		}
	})
	return newest, err
}

// AnotherAgentsReview is the newest head another agent reviewed on row's task and role, including
// the same place and places reused after later reviews. A row with its own head needs none, and
// a row of no task has no other-agent history. Entries are comparable only within this role;
// equal entries break ties by token. An implicit own claim is normalized by ClaimOrOwn.
func AnotherAgentsReview(project string, rows []PhaseRow, row PhaseRow) (string, error) {
	if row.ReviewedHead != "" || row.StepTask == "" {
		return "", nil
	}
	agent, err := ClaimOrOwn(project, row.Issue, row.Role, row.Claim)
	if err != nil {
		return "", err
	}
	var newest ReviewRead
	var owner claim.Token
	err = reviewsOnTask(project, rows, row, func(token claim.Token, read ReviewRead) {
		if token != agent && (newest.Head == "" || read.Entry > newest.Entry || read.Entry == newest.Entry && token > owner) {
			newest, owner = read, token
		}
	})
	return newest.Head, err
}

// reviewsOnTask visits stored records on row's task and role, with row replacing its snapshot.
// A moved row of no step is outside the task filter already. Snapshot legacy heads retain their
// stored owners; row's map has already been folded before entry changed its claim and number.
func reviewsOnTask(project string, rows []PhaseRow, row PhaseRow, visit func(claim.Token, ReviewRead)) error {
	for _, other := range rows {
		if other.Issue != row.Issue || other.Role != row.Role || other.StepTask != row.StepTask || other.StepPlace == row.StepPlace {
			continue
		}
		if len(other.Reviews) == 0 && other.ReviewedHead != "" {
			agent, err := ClaimOrOwn(project, other.Issue, other.Role, other.Claim)
			if err != nil {
				return err
			}
			visit(agent, ReviewRead{Head: other.ReviewedHead, Entry: other.Entry})
		}
		for token, read := range other.Reviews {
			if read.Head != "" {
				visit(token, read)
			}
		}
	}
	for token, read := range row.Reviews {
		if read.Head != "" {
			visit(token, read)
		}
	}
	return nil
}

// rolePlace is role's work place nearest at (nearest), in line order, among its places in a task:
// its steps and, where merges is true, its retro (ReportRole) and merge. The work role, not the
// worker's role, keys the row: an owner's implementer step and retro keep their reports on the
// implementer's row while their runs name the architect. Its position is from 1 for a step and
// 0 for the retro and merge. ok is false where the task gives the role no work.
func rolePlace(role claim.Role, at TaskPlace, steps []PlanStep, merges bool) (TaskPlace, bool) {
	near := nearest{rank: at.Rank()}
	for _, step := range steps {
		if claim.Role(step.Role) == role {
			near.see(TaskPlace{Kind: PlaceStep, Position: step.Position})
		}
	}
	if merges {
		if role == ReportRole(steps, TaskPlace{Kind: PlaceRetro}) {
			near.see(TaskPlace{Kind: PlaceRetro})
		}
		if role == PlaceRole(PlaceMerge, PlanStep{}) {
			near.see(TaskPlace{Kind: PlaceMerge})
		}
	}
	return near.place, near.ok
}
