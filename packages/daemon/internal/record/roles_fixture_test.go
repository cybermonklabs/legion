package record

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func lineRole(p phase.Phase) claim.Role {
	place, ok := PlaceOn(phase.Order, p)
	if !ok {
		return ""
	}
	return PlaceRoleAt(TodaysSteps, place)
}

func runOfRole(runs []Run, issue string, role claim.Role) (Run, bool) {
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Role == role {
			return run, true
		}
	}
	return Run{}, false
}

func rowNow(rows []PhaseRow, runs []Run, issue string, role claim.Role) PhaseRow {
	row, _, _ := RoleRowNowRun(rows, runs, issue, role)
	return row
}
