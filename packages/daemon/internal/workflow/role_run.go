package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func StopActs(id int64, stop record.SuperviseRequest, lastStart int64, root *record.Issue) bool {
	return record.StopActs(id, stop, lastStart, root)
}

func ActingStop(run record.RoleRun, root record.Issue) int64 {
	return record.ActingStop(run, root)
}

func lastStartRow(run record.RoleRun) int64 {
	return record.LastStartRow(run)
}

func StartFor(run record.RoleRun, root record.Issue, generation uint64, current phase.Phase) bool {
	return record.StartFor(run, root, generation, current)
}

func queuedStartActs(run record.RoleRun, stop int64, current phase.Phase) bool {
	return record.QueuedStartActs(run, stop, current)
}

func StartActs(queued record.QueuedSupervise, stop int64, current phase.Phase) bool {
	return record.StartActs(queued, stop, current)
}

func StartsWork(request record.SuperviseRequest) bool {
	return record.StartsWork(request)
}

func OwedEntry(run record.RoleRun, root record.Issue, role claim.Role, entry int64) bool {
	return record.OwedEntry(run, root, role, entry)
}

func GivenEntry(run record.RoleRun, role claim.Role) int64 {
	return record.GivenEntry(run, role)
}

func queuedStart(run record.RoleRun) bool {
	return record.QueuedStart(run)
}
