package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CompletionRow is the row of the run a completion of role serving entry reports, among rows, the
// issue's phases rows, read on the task's rows alone (RowsOfTask: the rows of its steps and the
// rows of no step): in a plan of several tasks the role's row with the highest entry can be another
// task's, whose claim, record and verdict a completion of this task must not overwrite. Where role
// works the issue's phase (Issue.Works), it is the role's row where the task stands (RoleRowAt), so
// a role that stands at two steps is held to the step it works; otherwise the task's row whose
// entry is the one served, since a step's start raises its entry above every row of its role
// (workflow's enter), so no two rows of a role stand on one entry, and the served entry names the
// run whichever of the role's places the task stands at since, before, between or after its steps.
// Where no row of the task stands on that entry (a completion of no entry, of one a later run of
// its step raised past, or of one another task's row stands on), it is the role's row now among the
// task's rows (PhaseRowOf), the run the role ran last there, and where the role has no row there at
// all, the row RoleRowAt finds among them: the zero row stamped with the role's place in the task,
// or, where the task gives the role no place, the zero row of no step, never another task's row
// now. issue is the completion's, read for whether role works its phase and the phase it stands in
// (StandsAt); task is "" for an issue with no plan rows, every row of which is the task's, and at
// is where the task stands, on steps.
func CompletionRow(rows []PhaseRow, issue Issue, role claim.Role, entry int64, task string, at TaskPlace, steps []PlanStep, merges bool) PhaseRow {
	standsIn := StandsAt(issue)
	ofTask := RowsOfTask(rows, task)
	if issue.Works(role) {
		row, _, _ := RoleRowAt(ofTask, role, task, at, steps, merges, standsIn)
		return row
	}
	if row, ok := rowOnEntry(ofTask, role, entry); ok {
		return row
	}
	if now := PhaseRowOf(ofTask, role); now.Role == role {
		return now
	}
	row, _, _ := RoleRowAt(ofTask, role, task, at, steps, merges, standsIn)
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
// of it, two of which an issue can hold (WorkerClaim), left out. WorkerClaimOfRow reads both
// spellings of the role's own claim as its token. worker is "" for an issue whose key names no
// claim (claim.IsIssueKey), whose role has one worker, so every row of the role is its. The
// workflow's stepRunRow says what a step's row carries from these rows, HandoffNamedBefore which
// records they hold back from a completion (HandoffNotNew), and OtherStepsEntry which of their
// entries a completion's entry is held behind.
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

// ClockSkew bounds how far the clock of a service that stamps a moment the daemon reads and the
// daemon's own clock may disagree, wherever a rule places such a moment against one the daemon
// stamped: GitHub's submission of a review against the reviewer's completion and against the raise
// of its entry (the workflow's reviewersAnswer and earlierRound), and Dispatch's write of a handoff
// record against the raise of the entry a completion naming it serves (HandoffNotNew). It is sized
// to skew alone: a real answer follows the completion it answers within the minute the stuck
// notice, the architect's request and the reviewer's review take, and a worker writes the record
// of a run after the start that raised the run's entry reached it.
const ClockSkew = 10 * time.Second

// HandoffNotNew says whether handoff, the record a completion of role on issue by worker names, is
// no record of the run the completion reports, which the workflow refuses (HANDOFF_NOT_NEW) and the
// completion route reads no pull request for: a record that worker named before
// (HandoffNamedBefore), or one written before that run began. row is the row of that run
// (CompletionRow) and entry the entry the completion serves, its claim's. A run begins when its
// entry is raised (PhaseRow.EntryRaisedAt), and written is when Dispatch wrote the record, so a
// record written more than ClockSkew before row's entry was raised was written for another run.
// That half refuses what the rows no longer show: a new generation's clear keeps one row of a role,
// its row now (Store.ClearGeneration), and the rows of a second agent of the role and of the
// agent's other steps go with the records they held, which the agent's session can still name.
//
// The time is judged only where the completion serves the entry row stands on: a completion of no
// entry serves none, a row raised past the entry served holds no time of it, and the completion of
// an earlier entry the entry fence takes (intake.EntryFence) reports a run that began before row's.
// It is judged only where both times are known: written is zero where Dispatch answered no time,
// and a row no entry was raised on holds none; the rows alone judge such a completion.
func HandoffNotNew(rows []PhaseRow, row PhaseRow, issue Issue, role claim.Role, worker claim.Token, entry int64, handoff string, written time.Time) (bool, error) {
	if entry > 0 && row.Entry == entry && !written.IsZero() && !row.EntryRaisedAt.IsZero() && written.Before(row.EntryRaisedAt.Add(-ClockSkew)) {
		return true, nil
	}
	return HandoffNamedBefore(rows, issue, role, worker, handoff)
}

// HandoffNamedBefore says whether handoff, the record a completion of role on issue by worker
// names, is a record that worker named before, the rows' half of HandoffNotNew: the last record of
// any row of its runs (PhaseRow.LastHandoff over RowsOfWorker), at whichever step or task of the
// issue, not only the row of the run the completion reports. Each run of a step ends with a record
// its agent writes for it, so a record a row of the same agent holds is the report of another run:
// one of a later step a return went back from, or one a late report spent on a stopped step (the
// workflow's spendLateHandoff), whatever step of another task the agent ran since. A record of
// another agent of the role is no record of worker's, and a new record is in no row. worker is as
// RowsOfWorker takes it.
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

// OtherStepsEntry is the highest entry of another step or retro run by row's worker, among that
// worker's runs (RowsOfWorker), for a completion serving entry, and 0 for entry 0: a completion of
// no entry, which the entry fence does not compare (EntriesDiffer). Rows of another agent of the
// same role do not make this worker's turn stale. The worker is row's own (WorkerClaimOfRow, which
// reads the stored claim, both spellings of the role's own claim among them), read only where a
// row of another step of the role stands on an entry.
func OtherStepsEntry(rows []PhaseRow, row PhaseRow, issue Issue, entry int64) (int64, error) {
	otherStep := func(other PhaseRow) bool {
		return other.Role == row.Role && (other.StepTask != row.StepTask || other.StepPlace != row.StepPlace) && other.Entry > 0
	}
	if entry <= 0 || !slices.ContainsFunc(rows, otherStep) {
		return 0, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return 0, err
	}
	worker, err := WorkerClaimOfRow(project, issue.Key, row.Role, row)
	if err != nil {
		return 0, err
	}
	runs, err := RowsOfWorker(rows, issue, row.Role, worker)
	if err != nil {
		return 0, err
	}
	var highest int64
	for _, run := range runs {
		if otherStep(run) {
			highest = max(highest, run.Entry)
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
