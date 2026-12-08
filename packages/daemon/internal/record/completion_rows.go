package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CompletionRow is the phases row of the run that role's completion of a phase its task has left
// reports, among rows, issue's phases rows, read on the task's rows alone (RowsOfTask): in a plan
// of several tasks the role's newest row can be another task's, whose claim, record and verdict a
// completion of this task must not overwrite. A phase worker's entry is its run's (run_entries.go),
// so the run is the one of runs, the issue's entry runs (Store.EntryRuns), that is task's and
// whose start raised entry, the entry the completion serves, at generation; its row is the row of
// that run's step (StepRowOf), whichever of the role's places the task stands at since, before,
// between or after its steps. Where no run of the task stands on that entry (a completion of no
// entry, or of one a later run of its step raised past), it is the role's row now among the task's
// rows (RoleRowNow over the task's runs), the run the role ran last there, and where the role has
// no row there at all, the zero row stamped with role, never another task's row. task is "" for an
// issue with no plan rows, every row and run of which is the task's. A completion of the phase the
// task stands in is read on the role's row where the task stands, which its callers read
// themselves.
func CompletionRow(rows []PhaseRow, runs []Run, issue string, generation uint64, role claim.Role, entry int64, task string) PhaseRow {
	ofTask := RowsOfTask(rows, task)
	var taskRuns []Run
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Role != role || task != "" && run.Ref.Task().String() != task {
			continue
		}
		if entry > 0 && run.Ref.Generation() == generation && run.Entry.Entry == entry {
			row, _ := StepRowOf(ofTask, role, run.Ref.Task().String(), run.Ref.Position())
			return row
		}
		taskRuns = append(taskRuns, run)
	}
	return RoleRowNow(ofTask, taskRuns, issue, role)
}

// RowRun is the run, among runs (Store.EntryRuns), whose start raised the entry row's step stands
// on at generation: EntryRunAt at the place of that step, the retro on the implementer's row of
// place 0 and the merge on the merger's, which is the entry of that step's run as its row's was;
// for a row of no step, of an issue with no plan rows or one a new generation's clear kept, the
// role's entry now (EntryRunAt of no place). It is the run a completion of the run row holds is
// fenced against (intake.EntryFence) and whose started task says it ran unreported.
func RowRun(runs []Run, issue string, generation uint64, row PhaseRow) Run {
	place := row.Place()
	return EntryRunAt(runs, issue, generation, row.Role, place, place.Task != "")
}

// Place is the step this row records: its task, kind and position. Place 0 is the
// implementer's retro or the merger's merge. A row of no task has no place.
func (row PhaseRow) Place() StepPlace {
	if row.StepTask == "" {
		return StepPlace{}
	}
	kind := PlaceStep
	if row.StepPlace == 0 {
		kind = PlaceRetro
		if row.Role == claim.RoleMerger {
			kind = PlaceMerge
		}
	}
	return StepPlace{Task: row.StepTask, Kind: kind, Place: row.StepPlace}
}

// EntryWorker is the claim that works a step: entry's claim when it belongs to
// issue's generation and project, otherwise the claim a start of step will run on
// (StepRunClaim). An older entry supplies a number, not a worker.
func EntryWorker(project string, issue Issue, role claim.Role, entry Run, step PlanStep, planned bool) (claim.Token, error) {
	project, err := claim.ProjectToken(project)
	if err != nil {
		return "", err
	}
	if entry.Ref.Generation() == issue.Generation {
		if worker, ours := entry.ClaimOf(project); ours {
			return worker, nil
		}
	}
	return StepRunClaim(project, issue.Key, role, step, planned)
}

// RowsOfTask is the phases rows among rows of task's steps and the rows of no step, which stand for
// a step's row until its entry moves them to the step (RowOfNoStep), so the role's row now among
// them is the row of task's step and not the row of another task's step entered later; every row
// where task is "", a run with no plan rows or a copy read for no task.
func RowsOfTask(rows []PhaseRow, task string) []PhaseRow {
	if task == "" {
		return rows
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row PhaseRow) bool { return row.StepTask != "" && row.StepTask != task })
}

// AgentRows are the rows of role whose latest runs (Store.Runs) name worker, including
// runs that raised no entry. Ownership comes from Run.Claim, not from the entry's number.
// A row of no step with no run is the legacy role's own row; a record key with no claim
// (worker == "") has one worker of each role.
func AgentRows(rows []PhaseRow, runs []Run, issue Issue, role claim.Role, worker claim.Token) ([]PhaseRow, error) {
	var of []PhaseRow
	for _, row := range rows {
		ours, err := agentHasRow(row, runs, issue, role, worker)
		if err != nil {
			return nil, err
		}
		if ours {
			of = append(of, row)
		}
	}
	return of, nil
}

// PriorHandoff finds a record held by any row of this completing agent's runs. Such a
// record reports an earlier run, including a stopped run whose late completion spent it.
// Dispatch's write time is not read: a refused completion leaves its record unused.
func PriorHandoff(rows []PhaseRow, runs []Run, issue Issue, role claim.Role, worker claim.Token, handoff string) (PhaseRow, bool, error) {
	for _, row := range rows {
		if row.LastHandoff != handoff {
			continue
		}
		ours, err := agentHasRow(row, runs, issue, role, worker)
		if err != nil {
			return PhaseRow{}, false, err
		}
		if ours {
			return row, true, nil
		}
	}
	return PhaseRow{}, false, nil
}

// HoldsHandoff says whether a row of role among rows holds handoff as the record its agent named
// last (PhaseRow.LastHandoff). PriorHandoff asks whose run such a row is and no other: where no
// row of role holds handoff, it finds the record new whatever runs it is given, so a caller reads
// those runs only where one does.
func HoldsHandoff(rows []PhaseRow, role claim.Role, handoff string) bool {
	return slices.ContainsFunc(rows, func(row PhaseRow) bool { return row.Role == role && row.LastHandoff == handoff })
}

// agentHasRow shares the ownership rule without allocating a filtered slice for a handoff read.
func agentHasRow(row PhaseRow, runs []Run, issue Issue, role claim.Role, worker claim.Token) (bool, error) {
	if row.Role != role {
		return false, nil
	}
	if worker == "" {
		return true, nil
	}
	var run Run
	if row.StepTask == "" {
		run, _ = RoleLastRun(runs, issue.Generation, role)
	} else {
		run, _ = RunAtPlace(runs, issue.Key, row.Place())
	}
	if run.Role == role && run.Claim != "" {
		return run.Claim == worker, nil
	}
	if row.StepTask != "" {
		return false, nil
	}
	if row.Claim != "" {
		return row.Claim == worker, nil
	}
	own, err := StepRunClaim(issue.Project, issue.Key, role, PlanStep{}, false)
	return own == worker, err
}

// OtherRunEntry is the highest entry this run's claim raised on another step or retro
// of the same role. Another agent's entries do not make this agent's turn stale.
func OtherRunEntry(runs []Run, current Run, entry int64) int64 {
	if entry <= 0 || current.Claim == "" {
		return 0
	}
	var highest int64
	for _, run := range runs {
		if run.Ref.Issue() == current.Ref.Issue() && run.Role == current.Role && run.Claim == current.Claim && run.Ref.Place() != current.Ref.Place() {
			highest = max(highest, run.Entry.Entry)
		}
	}
	return highest
}

// RunPlace is the place of the step whose run row holds, on a task whose steps are steps standing
// at at: the step row ran (PhaseRow.StepPlace), and for a row of no step, one a new generation
// cleared or the release before wrote, its role's place nearest at (rolePlace): the place a
// completion's key names for a role at two steps, and the place a report's run stands at.
func RunPlace(row PhaseRow, at TaskPlace, steps []PlanStep, merges bool) int {
	if row.StepTask == "" {
		place, _ := rolePlace(row.Role, at, steps, merges)
		return place.Position
	}
	return row.StepPlace
}

// StandsTwice says whether steps name role at two places or more: a role that stands at two steps
// of one task, whose runs keep a row each.
func StandsTwice(role claim.Role, steps []PlanStep) bool {
	places := 0
	for _, step := range steps {
		if claim.Role(step.Role) == role {
			places++
		}
	}
	return places >= 2
}
