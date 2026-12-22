package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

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
	Step                       int
	Op                         SuperviseOp
	Outcome                    RecoveryOutcome
	Refusal                    string
	ActingLaunch, FailedLaunch uint64
	QueuedAt, EndedAt          time.Time
}

type RecoveryRef struct {
	Case RecoveryCase `json:"case"`
	Step int          `json:"step"`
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

func RecoveryHeld(issue Issue, members []Issue) RecoveryHold {
	var hold RecoveryHold
	if issue.Status == "backlog" {
		hold.Reason = "the issue is in backlog"
	} else if issue.Status == DoneStatus || issue.Phase == phase.Done {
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
	// A root's own end or legacy linger does not stop an open child. Backlog
	// is a stop of the entire line, including across a gap in the known parents.
	if found && root.Status == "backlog" {
		hold.Reason = "the issue's tree root is in backlog"
		return hold
	}
	for _, ancestor := range Ancestors(issue, byKey) {
		if ancestor.Key != issue.Tree && ancestor.Status == "backlog" {
			hold.Reason = "ancestor " + ancestor.Key + " is in backlog"
			break
		}
	}
	return hold
}
