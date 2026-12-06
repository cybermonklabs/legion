package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RoleRowAt is role's row among rows where the task of an issue stands, the place in the task of
// the role's row (rolePlace; the zero place for RowNow), and how it was found (RowFound). The task
// is task, "" for an issue with no plan rows; it stands at at on steps, and its issue stands in
// standsIn (StandsAt). It is the one rule of the row of a role where the task stands: the row
// every reader with a walk reads and writes back, and the row a step's entry raises, so a read, a
// write and an entry of a role land on one row.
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
// task gives the role no place, as after a later version of the plan took its step away, and for
// every role of an issue with no plan rows, it is the role's row now (PhaseRowOf, RowNow), the row
// of the run it ran last, on the step that row names: the zero row of no step where the role has
// none. An entry raises that row on the step it names, so every read, write and entry of such a
// role lands on one row.
func RoleRowAt(rows []PhaseRow, role claim.Role, task string, at TaskPlace, steps []PlanStep, merges bool, standsIn phase.Phase) (row PhaseRow, place TaskPlace, found RowFound) {
	if task == "" {
		return PhaseRowOf(rows, role), TaskPlace{}, RowNow
	}
	if at.Kind == "" {
		at, _ = PlaceOn(Line(steps, merges), standsIn)
	}
	place, ok := rolePlace(role, at, steps, merges)
	if !ok {
		return PhaseRowOf(rows, role), TaskPlace{}, RowNow
	}
	row, found = StepRowOf(rows, role, task, place.Position)
	return row, place, found
}

// RowFound is how a role's row was found (RoleRowAt, StepRowOf, RunningStep.RowOf).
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

// RowOf reads the row of step from the provenance RunningOf recorded: a step synthesized without
// plan rows reads its role's row now (PhaseRowOf, RowNow); a planned step reads only its own task
// and place (StepRowOf), including a planned task named default. The zero RunningStep keeps the
// strict planned lookup.
func (step RunningStep) RowOf(rows []PhaseRow) (PhaseRow, RowFound) {
	if step.noPlanRows {
		return PhaseRowOf(rows, step.Role), RowNow
	}
	return StepRowOf(rows, step.Role, step.Task, step.Place.Position)
}

// StepRowOf is role's row among rows of the step at place of task (place 0 for the retro and the
// merge), and how it was found (RowFound): the row the step's runs wrote; else the role's row of
// no step, which stands for the step's row until the step's own row stands; else the zero row
// stamped with role, task and place. It is the lookup of the row of a step whose place is known;
// the start's list of the tasks handed off with no pull request, which reads each task's
// implementer's step's row among many issues' rows, states the same rule in SQL
// (handedOffTasksSQL), so a change of the rule changes StepRowOf and handedOffTasksSQL together.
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

// LatestStepTask is the task of the step the latest row of rows that names token runs
// (PhaseRow.StepTask), by the moment its entry was raised and then by its entry (RaisedAfter): ""
// where no row names token, and where the latest one names no step, as a row raised before the
// plan does. Where claims go by task each agent runs in a claim of its own (PlaceClaim), so it
// is the task of the step that agent ran last: the task of a completion that arrives after its
// step ended (api's completingTask), and the task whose pull request a reviewer that runs no
// reviewer step reviews (the daemon's reviewHead).
func LatestStepTask(rows []PhaseRow, token claim.Token) string {
	var latest *PhaseRow
	for at := range rows {
		row := &rows[at]
		if row.Claim == token && (latest == nil || row.RaisedAfter(*latest)) {
			latest = row
		}
	}
	if latest == nil {
		return ""
	}
	return latest.StepTask
}

// RaisedAfter says whether p's entry was raised after other's: by the moment each was raised
// (EntryRaisedAt), and at one moment by the entry. It is the one order of the rows of one claim
// (LatestStepTask, the workflow's completionScope): a key's agent works a step of each of two roles
// in one claim, and each role numbers its entries apart, so the entries of two roles do not order
// the claim's rows.
func (p PhaseRow) RaisedAfter(other PhaseRow) bool {
	return p.EntryRaisedAt.After(other.EntryRaisedAt) || p.EntryRaisedAt.Equal(other.EntryRaisedAt) && p.Entry > other.Entry
}

// AnotherAgentsReview is the commit another agent's review on row's task read, which the task of a
// review step of a role of the deployment or of the plan names where its own row holds no commit
// (reviewround.AnotherAgentsSentence, workflow's namingTheReviewRound), among rows: where row holds
// no commit of its own (ReviewedHead "") and names a step (StepTask), the commit held by the row
// of row's role on row's task at the nearest earlier place, from 1, whose agent is another than
// row's and whose review read one. An empty Claim names the role's own claim, as WorkerClaimOfRow
// reads it; it is the same agent as an explicit token of that role's own claim. "" for every other
// row: one that holds a commit, one that names no step, and one with no such row before it. A row
// holds no commit while its agent has no review of its own on the task, so such an agent reads the
// whole change and is told what another agent's review read, so it can see what changed since.
func AnotherAgentsReview(rows []PhaseRow, row PhaseRow) string {
	if row.ReviewedHead != "" || row.StepTask == "" {
		return ""
	}
	commit, nearest := "", 0
	for _, other := range rows {
		if other.Role != row.Role || other.StepTask != row.StepTask || other.StepPlace <= nearest || other.StepPlace >= row.StepPlace ||
			other.ReviewedHead == "" {
			continue
		}
		same := other.Claim == row.Claim
		if !same && (other.Claim == "" || row.Claim == "") {
			named := other.Claim
			if named == "" {
				named = row.Claim
			}
			agent, ok := named.Slot()
			same = ok && agent == claim.RoleAgentName(row.Role)
		}
		if !same {
			commit, nearest = other.ReviewedHead, other.StepPlace
		}
	}
	return commit
}

// rolePlace is role's place nearest at (nearest), in line order, among its places in a task whose
// steps are steps: its steps, and where merges is true the retro, the implementer's
// (phase.RoleFor), and the merge, the merger's; a step's position from 1, 0 for the retro and the
// merge (PhaseRow.StepPlace). ok is false, and the place the zero place, where the task gives the
// role no place.
func rolePlace(role claim.Role, at TaskPlace, steps []PlanStep, merges bool) (TaskPlace, bool) {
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
	return near.place, near.ok
}
