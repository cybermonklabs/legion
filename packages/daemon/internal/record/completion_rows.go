package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CompletionRow is the row of the run a completion of role serving entry reports, among rows, the
// issue's phases rows: where role works the issue's phase (Issue.Works), its row where the task
// stands (RoleRowAt), so a role that stands at two steps is held to the step it works; otherwise
// the task's row whose entry is the one served, since a step's start raises its entry above every
// row of its role (workflow's enter), so no two rows of a role stand on one entry, and the served
// entry names the run whichever of the role's places the task stands at since, before, between or
// after its steps. Where no row of the task stands on that entry (a completion of no entry, or of
// one a later run of its step raised past), it is the role's row now among the task's rows
// (PhaseRowOf), the run the role ran last there, and where the role has no row there at all, the
// row RoleRowAt stamps for it. The task's rows are the rows of its steps and the rows of no step
// (RowsOfTask): in a plan of several tasks the role's row with the highest entry can be another
// task's, whose claim, record and verdict a completion of this task must not overwrite. issue is
// the completion's, read for whether role works its phase and the phase it stands in (StandsAt);
// task is "" for an issue with no plan rows, every row of which is the task's, and at is where the
// task stands, on steps.
func CompletionRow(rows []PhaseRow, issue Issue, role claim.Role, entry int64, task string, at TaskPlace, steps []PlanStep, merges bool) PhaseRow {
	standsIn := StandsAt(issue)
	if issue.Works(role) {
		row, _, _ := RoleRowAt(rows, role, task, at, steps, merges, standsIn)
		return row
	}
	ofTask := RowsOfTask(rows, task)
	if row, ok := rowOnEntry(ofTask, role, entry); ok {
		return row
	}
	if now := PhaseRowOf(ofTask, role); now.Role == role {
		return now
	}
	row, _, _ := RoleRowAt(rows, role, task, at, steps, merges, standsIn)
	return row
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

// RowsOfWorker is the phases rows of role among rows, issue's, whose worker (WorkerClaimOfRow) is
// worker, one claim of role on issue: the runs of one agent of the role, the rows of another agent
// of it, two of which an issue can hold (WorkerClaim), left out, by the comparison OtherStepsEntry
// makes, which reads both spellings of the role's own claim as its token. worker is "" for an issue
// whose key names no claim (claim.IsIssueKey), whose role has one worker, so every row of the role
// is its. The workflow's stepRunRow says what a step's row carries from these rows, and
// HandoffNamedBefore which records they hold back from a completion.
func RowsOfWorker(rows []PhaseRow, issue Issue, role claim.Role, worker claim.Token) ([]PhaseRow, error) {
	var project string
	if worker != "" {
		var err error
		if project, err = claim.ProjectToken(issue.Project); err != nil {
			return nil, err
		}
	}
	var of []PhaseRow
	for _, row := range rows {
		if row.Role != role {
			continue
		}
		if worker != "" {
			rowWorker, err := WorkerClaimOfRow(project, issue.Key, role, row)
			if err != nil {
				return nil, err
			}
			if rowWorker != worker {
				continue
			}
		}
		of = append(of, row)
	}
	return of, nil
}

// HandoffNamedBefore says whether handoff, the record a completion of role on issue by worker
// names, is a record that worker named before: the last record of any row of its runs
// (PhaseRow.LastHandoff over RowsOfWorker), at whichever step or task of the issue, not only the
// row of the run the completion reports. Such a completion carries no handoff written since, which
// the workflow refuses (HANDOFF_NOT_NEW) and the completion route reads no pull request for. Each
// run of a step ends with a record its agent writes for it, so a record a row of the same agent
// holds is the report of another run: one of a later step a return went back from, or one a late
// report spent on a stopped step (the workflow's spendLateHandoff), whatever step of another task
// the agent ran since. A record of another agent of the role is no record of worker's, and a new
// record is in no row. worker is as RowsOfWorker takes it.
func HandoffNamedBefore(rows []PhaseRow, issue Issue, role claim.Role, worker claim.Token, handoff string) (bool, error) {
	runs, err := RowsOfWorker(rows, issue, role, worker)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(runs, func(run PhaseRow) bool { return run.LastHandoff == handoff }), nil
}

// rowOnEntry is role's row among rows that stands on entry, and whether one does: none for entry 0,
// and at most one otherwise, since no two rows of a role stand on one entry (workflow's enter): the
// run a completion serving that entry reports.
func rowOnEntry(rows []PhaseRow, role claim.Role, entry int64) (PhaseRow, bool) {
	if entry > 0 {
		for _, row := range rows {
			if row.Role == role && row.Entry == entry {
				return row, true
			}
		}
	}
	return PhaseRow{}, false
}

// OtherStepsEntry is the highest entry of another step or retro run by row's worker, for a
// completion serving entry, and 0 for entry 0: a completion of no entry, which the entry fence
// does not compare (EntriesDiffer). Rows of another agent of the same role do not make this
// worker's turn stale. WorkerClaimOfRow reads the stored claim, including the empty spelling of
// the role's own claim.
func OtherStepsEntry(rows []PhaseRow, row PhaseRow, issue Issue, entry int64) (int64, error) {
	if entry <= 0 {
		return 0, nil
	}
	var highest int64
	var project string
	var worker claim.Token
	for _, other := range rows {
		if other.Role != row.Role || other.StepTask == row.StepTask && other.StepPlace == row.StepPlace || other.Entry <= highest {
			continue
		}
		if worker == "" {
			var err error
			if project, err = claim.ProjectToken(issue.Project); err != nil {
				return 0, err
			}
			if worker, err = WorkerClaimOfRow(project, issue.Key, row.Role, row); err != nil {
				return 0, err
			}
		}
		otherWorker, err := WorkerClaimOfRow(project, issue.Key, row.Role, other)
		if err != nil {
			return 0, err
		}
		if otherWorker == worker {
			highest = other.Entry
		}
	}
	return highest, nil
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
