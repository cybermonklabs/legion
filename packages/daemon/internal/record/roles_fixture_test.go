package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// lineRole is the role that works p on today's line, the line of the task default a fixture of a
// run with no plan rows walks (TodaysSteps, then the retro and the merge); "" for a phase that line
// holds no place of. It is recordtest.LineRole for this package's own tests, which cannot import
// recordtest.
func lineRole(p phase.Phase) claim.Role {
	place, ok := PlaceOn(phase.Order, p)
	if !ok {
		return ""
	}
	return PlaceRoleAt(TodaysSteps, place)
}

// runOfRole is the first of runs that is of issue and that role works, in their order, and true:
// the run a test that seeded one run of role on issue reads back (recordtest.RunOfRole).
func runOfRole(runs []Run, issue string, role claim.Role) (Run, bool) {
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Role == role {
			return run, true
		}
	}
	return Run{}, false
}

// rowNow is role's row now among rows over every task, the row RoleRowNowRun chooses
// (recordtest.RowNow).
func rowNow(rows []PhaseRow, runs []Run, issue string, role claim.Role) PhaseRow {
	row, _, _ := RoleRowNowRun(rows, runs, issue, role)
	return row
}
