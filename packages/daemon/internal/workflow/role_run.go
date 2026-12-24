package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func StopActs(id int64, stop record.SuperviseRequest, lastStart int64, root *record.Issue) bool {
	switch stop.Op {
	case "tree_close":
		return root != nil && root.LingersAt(stop.Linger)
	case "suspend", "step_stop", "release", "issue_close":
		return id <= 0 || id >= lastStart
	default:
		return false
	}
}

func actingStop(run record.RoleRun, root record.Issue) int64 {
	lastStart := lastStartRow(run)
	var stop int64
	for _, queued := range run.Queued {
		if StopActs(queued.ID, queued.Request, lastStart, &root) {
			stop = max(stop, queued.ID)
		}
	}
	return stop
}

func lastStartRow(run record.RoleRun) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.LastStartRow
}

func StartFor(run record.RoleRun, root record.Issue, generation uint64, current phase.Phase) bool {
	stop := actingStop(run, root)
	if queuedStartActs(run, stop, current) {
		return false
	}
	held := run.Claim
	if stop != 0 || held == nil || held.Tree != root.Key {
		return true
	}
	holds := held.Pending != nil && held.Pending.StillWorked(generation, current, held.State)
	return !slices.Contains(supervise.LiveStates(), held.State) && !(holds && held.State == supervise.StateLaunchUncertain)
}

func queuedStartActs(run record.RoleRun, stop int64, current phase.Phase) bool {
	for _, queued := range run.Queued {
		if startActs(queued, stop, current) {
			return true
		}
	}
	return false
}

func startActs(queued record.QueuedSupervise, stop int64, current phase.Phase) bool {
	return StartsWork(queued.Request) && queued.Request.Phase == current && queued.ID > stop
}

// of the claims nothing will wake (StartFor), admission's worker silence classification
// (unpromptedPhaseWorker), the
func StartsWork(request record.SuperviseRequest) bool {
	return request.Op == "start" && !request.News
}

func OwedEntry(run record.RoleRun, root record.Issue, role claim.Role, entry int64) bool {
	if GivenEntry(run, role) >= entry {
		return false
	}
	stop := actingStop(run, root)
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

func queuedStart(run record.RoleRun) bool {
	for _, queued := range run.Queued {
		if StartsWork(queued.Request) {
			return true
		}
	}
	return false
}
