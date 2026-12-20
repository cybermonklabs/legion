package recordtest

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LineRole is the role that works p on today's line, the line of the task default a seed of a run
// with no plan rows walks (record.TodaysSteps, then the retro and the merge): the worker a test that
// seeds such a run at p seeded there. It is "" for a phase that line holds no place of. No daemon
// code reads a role from a phase alone: the daemon reads it from the step and its run.
func LineRole(p phase.Phase) claim.Role {
	place, ok := record.PlaceOn(phase.Order, p)
	if !ok {
		return ""
	}
	return record.PlaceRoleAt(record.TodaysSteps, place)
}

// RunOfRole is the first of runs that is of issue and that role works (record.Run.Role), in the
// order runs come in, and true; the zero Run and false where role works none of them: the run a test
// that seeded one run of role on issue reads back.
func RunOfRole(runs []record.Run, issue string, role claim.Role) (record.Run, bool) {
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Role == role {
			return run, true
		}
	}
	return record.Run{}, false
}

// RowNow is role's row now among rows, issue's phases rows, over every task: the row
// record.RoleRowNowRun chooses, which a test compares with the store's statements that order a
// role's rows by the same rule.
func RowNow(rows []record.PhaseRow, runs []record.Run, issue string, role claim.Role) record.PhaseRow {
	row, _, _ := record.RoleRowNowRun(rows, runs, issue, role)
	return row
}
