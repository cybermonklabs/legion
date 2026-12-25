package record

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func StopActs(id int64, stop SuperviseRequest, lastStart int64, root *Issue) bool {
	switch stop.Op {
	case "tree_close":
		return root != nil && root.LingersAt(stop.Linger)
	case "suspend", "step_stop", "release", "issue_close":
		return id <= 0 || id >= lastStart
	default:
		return false
	}
}

func ActingStop(run RoleRun, root Issue) int64 {
	lastStart := LastStartRow(run)
	var stop int64
	for _, queued := range run.Queued {
		if StopActs(queued.ID, queued.Request, lastStart, &root) {
			stop = max(stop, queued.ID)
		}
	}
	return stop
}

func LastStartRow(run RoleRun) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.LastStartRow
}

func StartFor(run RoleRun, root Issue, generation uint64, current phase.Phase) bool {
	stop := ActingStop(run, root)
	if QueuedStartActs(run, stop, current) {
		return false
	}
	held := run.Claim
	if stop != 0 || held == nil || held.Tree != root.Key {
		return true
	}
	holds := held.Pending != nil && held.Pending.StillWorked(generation, current, held.State)
	return !slices.Contains(supervise.LiveStates(), held.State) && !(holds && held.State == supervise.StateLaunchUncertain)
}

func QueuedStartActs(run RoleRun, stop int64, current phase.Phase) bool {
	for _, queued := range run.Queued {
		if StartActs(queued, stop, current) {
			return true
		}
	}
	return false
}

func StartActs(queued QueuedSupervise, stop int64, current phase.Phase) bool {
	return StartsWork(queued.Request) && queued.Request.Phase == current && queued.ID > stop
}

func stepWorkMatches(run Run, task, branch string) bool {
	runTask := run.Ref.Task().String()
	return (task == runTask || task == "" && runTask == "default") &&
		cmp.Or(branch, claim.IssueBranch(run.Ref.Issue())) == run.Branch
}

func PhaseStartActs(queued QueuedSupervise, stop int64, issue Issue, run Run, current phase.Phase) bool {
	q := queued.Request
	return StartActs(queued, stop, current) && q.Role == run.Role && q.Tree == issue.Tree &&
		q.Generation == issue.GenerationOf("start", run.Role) && q.Entry == run.Entry.Entry &&
		stepWorkMatches(run, q.PlanTask, q.Branch)
}

func PhaseEntryPending(c *RoleClaim, issue Issue, run Run, current phase.Phase) bool {
	if c == nil || c.Tree != issue.Tree || c.Pending == nil || !c.PendingHasText {
		return false
	}
	p, entry := c.Pending, run.Entry.Entry
	return p.StillWorked(issue.GenerationOf("start", run.Role), current, c.State) &&
		cmp.Or(p.Role, c.Role) == run.Role &&
		(p.Entry == entry || p.PhaseAssignment && p.PhaseAssignmentEntry == entry) &&
		stepWorkMatches(run, p.PlanTask, p.Branch)
}

func StartsWork(request SuperviseRequest) bool {
	return request.Op == "start" && !request.News
}

func OwedEntry(run RoleRun, root Issue, role claim.Role, entry int64) bool {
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

func GivenEntry(run RoleRun, role claim.Role) int64 {
	if run.Claim == nil {
		return 0
	}
	return run.Claim.GivenEntryOf(role)
}

func QueuedStart(run RoleRun) bool {
	for _, queued := range run.Queued {
		if StartsWork(queued.Request) {
			return true
		}
	}
	return false
}
