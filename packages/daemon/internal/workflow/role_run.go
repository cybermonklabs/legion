package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func StopActs(id int64, stop record.SuperviseRequest, lastStart int64, root *record.Issue) bool {
	switch stop.Op {
	case "tree_close":
		return root != nil && root.LingersAt(stop.Linger)
	case "end_session", "step_stop", "issue_close":
		return id <= 0 || id >= lastStart
	default:
		return false
	}
}

func ActingStop(run record.RoleRun, root record.Issue) int64 {
	lastStart := lastStartRow(run)
	var stop int64
	for _, queued := range run.Queued {
		if StopActs(queued.ID, queued.Request, lastStart, &root) {
			stop = max(stop, queued.ID)
		}
	}
	return stop
}

// ChildArchitectRetryStops distinguishes a pending suspension from a stop that ends the retry.
func ChildArchitectRetryStops(run record.RoleRun, root record.Issue) (ending, stopped bool) {
	lastStart := lastStartRow(run)
	for _, queued := range run.Queued {
		if !StopActs(queued.ID, queued.Request, lastStart, &root) {
			continue
		}
		if queued.Request.Op != "end_session" || queued.Request.Release {
			return false, true
		}
		ending = true
	}
	return ending, false
}

func lastStartRow(run record.RoleRun) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.LastStartRow
}

func queuedStartActs(run record.RoleRun, stop int64, current phase.Phase) bool {
	for _, queued := range run.Queued {
		if StartActs(queued, stop, current) {
			return true
		}
	}
	return false
}

func StartActs(queued record.QueuedSupervise, stop int64, current phase.Phase) bool {
	return queued.Request.StartsWork() && queued.Request.Phase == current && queued.ID > stop
}

// OwedEntry reports whether the role is owed a start for the entry. A role a person or the controller stopped is
// owed none while the stop holds (spec R36: "No older queued start, wait or retry starts stopped work."): an asked
// retry lifts the stop, and the role is owed its entry again.
func OwedEntry(run record.RoleRun, root record.Issue, role claim.Role, entry int64) bool {
	if stopHolds(run) {
		return false
	}
	if GivenEntry(run, role) >= entry {
		return false
	}
	stop := ActingStop(run, root)
	for _, queued := range run.Queued {
		if queued.Request.Op == "start" && queued.Request.Role == role && queued.Request.Entry >= entry && queued.ID > stop {
			return false
		}
	}
	return true
}

func GivenEntry(run record.RoleRun, role claim.Role) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.GivenEntryOf(role)
}

func stopHolds(run record.RoleRun) bool {
	return run.Claim != nil && run.Claim.StopHolds()
}
