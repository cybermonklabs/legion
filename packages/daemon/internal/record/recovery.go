package record

import "time"

// RecoveryCase identifies one ladder per claim. All provider failures of a phase
// worker share the failed-worker case, even when the next launch fails differently.
type RecoveryCase string

const (
	RecoveryTookNothing      RecoveryCase = "took-nothing"
	RecoveryClaimUnreachable RecoveryCase = "claim-unreachable"
	RecoveryProviderErrors   RecoveryCase = "provider-errors"
	RecoveryFailedWorker     RecoveryCase = "failed-worker"
)

type RecoveryOutcome string

const (
	RecoveryQueued  RecoveryOutcome = "queued"
	RecoveryActing  RecoveryOutcome = "acting"
	RecoveryRan     RecoveryOutcome = "ran"
	RecoveryRefused RecoveryOutcome = "refused"
	RecoverySpent   RecoveryOutcome = "spent"
)

// RecoveryMark is the durable record of the last step queued, tried or finished.
// ActingLaunch identifies a launch before the effect. FailedLaunch identifies
// the launch whose failure opened the ladder, not the one the ladder started.
type RecoveryMark struct {
	Step                       int // Zero if only a controller notice was queued.
	Op                         SuperviseOp
	Outcome                    RecoveryOutcome
	Refusal                    string
	ActingLaunch, FailedLaunch uint64
	RestartRow                 int64 // The exact phase start written by a failed worker's recovery.
	QueuedAt, EndedAt          time.Time
	ToldAt                     time.Time // Zero if no controller notice was queued.
}

type RecoveryRef struct {
	Case         RecoveryCase `json:"case"`
	Step         int          `json:"step"`
	FailedLaunch uint64       `json:"failedLaunch,omitempty"` // Only for failed-worker.
}

// FailedWorkerBinding is the plan task and numbered entry of the selected open run.
// PlanTask is empty when the run has no plan row.
type FailedWorkerBinding struct {
	PlanTask string
	Entry    int64
}

func RecoveryLadder(c RecoveryCase) []SuperviseOp {
	switch c {
	case RecoveryTookNothing, RecoveryProviderErrors:
		return []SuperviseOp{"compact", "fresh_session"}
	case RecoveryClaimUnreachable, RecoveryFailedWorker:
		return []SuperviseOp{"fresh_session"}
	default:
		return nil
	}
}

type RecoveryDue int

const (
	DueNothing RecoveryDue = iota
	DueStep
	DueNotice
	DueAsToday
)

// StallDue gives each completed step a full no-turn bound before escalating.
// A final refusal is already conclusive. The notice waits for a controller
// rather than spending the mark while it cannot be sent.
func StallDue(c RecoveryCase, mark RecoveryMark, found bool, now time.Time, bound time.Duration) (RecoveryDue, int) {
	if !found {
		return DueStep, 1
	}
	last := len(RecoveryLadder(c))
	switch mark.Outcome {
	case RecoveryQueued, RecoveryActing:
		return DueNothing, 0
	case RecoverySpent:
		return DueAsToday, 0
	case RecoveryRefused:
		if mark.Step == last {
			return DueNotice, 0
		}
	}
	if now.Before(mark.EndedAt.Add(bound)) {
		return DueNothing, 0
	}
	if mark.Step < last {
		return DueStep, mark.Step + 1
	}
	return DueNotice, 0
}

// ProviderErrorThreshold is the length of a new run that needs recovery. A
// counted failure after compaction can advance it sooner if no clean turn ran.
const ProviderErrorThreshold = 6

func ProviderErrorDue(mark RecoveryMark, found bool, run int, errorAt, cleanAt time.Time) (RecoveryDue, int) {
	if !found {
		if run >= ProviderErrorThreshold {
			return DueStep, 1
		}
		return DueNothing, 0
	}
	switch mark.Outcome {
	case RecoveryQueued, RecoveryActing:
		return DueNothing, 0
	case RecoverySpent:
		return DueAsToday, 0
	}
	cleanSince := cleanAt.After(mark.EndedAt)
	if mark.Step == 1 {
		if errorAt.After(mark.EndedAt) && (!cleanSince || run >= ProviderErrorThreshold) {
			return DueStep, 2
		}
		return DueNothing, 0
	}
	if mark.Outcome == RecoveryRefused {
		if cleanSince {
			return DueAsToday, 0
		}
		return DueNotice, 0
	}
	if run >= ProviderErrorThreshold && errorAt.After(mark.EndedAt) {
		return DueNotice, 0
	}
	return DueNothing, 0
}

func FailedWorkerDue(mark RecoveryMark, found bool, launch uint64) RecoveryDue {
	if !found {
		return DueStep
	}
	if launch <= mark.FailedLaunch {
		return DueNothing
	}
	return DueAsToday
}

// RecoveryHold reports distinct facts: an actual hold and a missing root to
// log. A missing root never hides a hold on the issue or a known ancestor.
type RecoveryHold struct {
	Reason      string
	MissingRoot string
}

func (h RecoveryHold) Held() bool { return h.Reason != "" }

// RecoveryStops supplies explicit stop decisions for an issue, its tree root,
// and each known ancestor between them. Nil hooks give unknown decisions.
// Unknown backlog uses the stored status; unknown label does not stop work.
type RecoveryStops struct {
	Backlog func(issue Issue) (stop, known bool)
	Label   func(issue Issue) (stop, known bool)
}

func (stops RecoveryStops) stopReason(issue *Issue) string {
	var backlog, known bool
	if stops.Backlog != nil {
		backlog, known = stops.Backlog(*issue)
	}
	if known && backlog {
		return "stopped by backlog"
	}
	if !known && issue.Status == "backlog" {
		return "in backlog"
	}
	if stops.Label != nil {
		if stop, known := stops.Label(*issue); known && stop {
			return "stopped by a label decision"
		}
	}
	return ""
}

// RecoveryHeld checks supplied stops and the subject's own terminal work.
func RecoveryHeld(issue Issue, members []Issue, stops RecoveryStops) RecoveryHold {
	var hold RecoveryHold
	if reason := stops.stopReason(&issue); reason != "" {
		hold.Reason = "the issue is " + reason
	} else if issue.Status == DoneStatus || issue.Status == "triage" || issue.Status == "icebox" {
		hold.Reason = "the issue's work has ended"
	}
	if issue.Tree == "" || issue.Key == issue.Tree {
		return hold
	}
	byKey := byKey(members)
	root, found := byKey[issue.Tree]
	if !found {
		hold.MissingRoot = issue.Tree
	}
	if hold.Held() {
		return hold
	}
	// A root's own end or legacy linger does not stop an open child.
	// Check the root's explicit stops even when the parent chain has a gap.
	if found {
		if reason := stops.stopReason(&root); reason != "" {
			hold.Reason = "the issue's tree root is " + reason
			return hold
		}
	}
	for _, ancestor := range Ancestors(issue, byKey) {
		if ancestor.Key == issue.Tree {
			continue
		}
		if reason := stops.stopReason(&ancestor); reason != "" {
			hold.Reason = "ancestor " + ancestor.Key + " is " + reason
			break
		}
	}
	return hold
}
