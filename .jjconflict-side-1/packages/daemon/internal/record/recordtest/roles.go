package recordtest

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func LineRole(p phase.Phase) claim.Role {
	place, ok := record.PlaceOn(phase.Order, p)
	if !ok {
		return ""
	}
	return record.PlaceRoleAt(record.TodaysSteps, place)
}

func RunOfRole(runs []record.Run, issue string, role claim.Role) (record.Run, bool) {
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Role == role {
			return run, true
		}
	}
	return record.Run{}, false
}

func RowNow(rows []record.PhaseRow, runs []record.Run, issue string, role claim.Role) record.PhaseRow {
	row, _, _ := record.RoleRowNowRun(rows, runs, issue, role)
	return row
}
