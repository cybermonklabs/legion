package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CompletionRow is the row of the run a completion of role serving entry reports, among rows, the
// issue's phases rows: where role works the issue's phase (Issue.Works), its row where the task
// stands (RoleRowAt), so a role that stands at two steps is held to the step it works; otherwise
// the row whose entry is the one served, since a step's start raises its entry above every row of
// its role (workflow's enter), so no two rows of a role stand on one entry, and the served entry
// names the run whichever of the role's places the task stands at since, before, between or after
// its steps. Where no row stands on that entry (a completion of no entry, or of one a later run of
// its step raised past), it is the role's row now (PhaseRowOf), the run the role ran last, and
// where the role has no row at all, the row RoleRowAt stamps for it. issue is the completion's,
// read for whether role works its phase and the phase it stands in (StandsAt); task is "" for an
// issue with no plan rows, and at is where the task stands, on steps.
func CompletionRow(rows []PhaseRow, issue Issue, role claim.Role, entry int64, task string, at TaskPlace, steps []PlanStep, merges bool) PhaseRow {
	standsIn := StandsAt(issue)
	if issue.Works(role) {
		row, _, _ := RoleRowAt(rows, role, task, at, steps, merges, standsIn)
		return row
	}
	if row, ok := rowOnEntry(rows, role, entry); ok {
		return row
	}
	if now := PhaseRowOf(rows, role); now.Role == role {
		return now
	}
	row, _, _ := RoleRowAt(rows, role, task, at, steps, merges, standsIn)
	return row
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

// OtherStepsEntry is the highest entry of another step or retro run by row's worker. Rows of
// another agent of the same role do not make this worker's turn stale. WorkerClaimOfRow reads
// the stored claim, including the empty spelling of the role's own claim.
func OtherStepsEntry(rows []PhaseRow, row PhaseRow, issue Issue) (int64, error) {
	var entry int64
	var project string
	var worker claim.Token
	for _, other := range rows {
		if other.Role != row.Role || other.StepTask == row.StepTask && other.StepPlace == row.StepPlace || other.Entry <= entry {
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
			entry = other.Entry
		}
	}
	return entry, nil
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
