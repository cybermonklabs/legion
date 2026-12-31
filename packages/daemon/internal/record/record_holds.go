package record

import (
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

type Hold struct {
	From   phase.Phase
	Reason HoldReason
	Since  *time.Time
}

type HoldReason string

const HoldEscalated HoldReason = "escalated"

const HoldTaskStopped HoldReason = "task-stopped"

const HoldForChildren HoldReason = "children"

const HoldPlanSinks HoldReason = "plan-sinks"

func TaskStanding(at phase.Phase, state TaskState, reason HoldReason, originUnknown bool) (phase.Phase, *Hold) {
	from := at
	if originUnknown {
		from = ""
	}
	switch state {
	case TaskHeld:
		return phase.Held, &Hold{From: from, Reason: reason}
	case TaskStopped:
		return phase.Held, &Hold{From: from, Reason: HoldTaskStopped}
	}
	return at, nil
}

func StandingOfTask(issue Issue, task PlanTask, line []phase.Phase) (phase.Phase, *Hold) {
	at, hold := TaskStanding(PhaseAt(line, task.Place, task.State), task.State, task.HoldReason, task.HoldOriginUnknown)
	switch {
	case issue.WaitHolds(task, at):
		return phase.AwaitingChildren, nil
	case at == phase.Admitted && issue.Awaiting != nil:
		return phase.AwaitingPerson, nil
	case at == phase.Admitted && issue.OwnState == IssueDone:
		return phase.Done, nil
	case task.State == TaskDone && issue.OwnState == IssueVerifying && (task.VerifyingOver || slices.Contains(line, phase.Merging)):
		return phase.Verifying, nil
	}
	return at, hold
}

func StartHeldByChildren(issue Issue, stored *StoredPlan, task string, at phase.Phase) bool {
	row, ok := stored.TaskOf(task)
	return ok && at != "" && issue.WaitHolds(row, at)
}

type Awaiting struct {
	Ask              string
	GateVersion      int
	Artifact         string
	AnsweredAt       *time.Time
	AnsweredBy       Answer
	AnsweredDetail   string
	AnsweredDocument *AnsweredDocument `json:",omitempty"`
	Since            EventMark
}

type AnsweredDocument struct {
	Version  int        `json:",omitempty"`
	Artifact string     `json:",omitempty"`
	Step     DesignStep `json:",omitempty"`
}

type Answer string

const (
	AnsweredByAsk        Answer = "ask"
	AnsweredByRetraction Answer = "retracted"
	AnsweredByClosed     Answer = "closed"
	AnsweredByReply      Answer = "reply"
	AnsweredByTurn       Answer = "turn"
	AnsweredByApproval   Answer = "approved"
	AnsweredByChanges    Answer = "changes_requested"
	AnsweredByVersion    Answer = "version"
	AnsweredByDecline    Answer = "declined"
)

type ChildrenWait struct {
	Owner       TaskID
	Start       phase.Phase
	Task        string
	TaskPull    PullRequestSnapshot `json:"-"`
	Reason      string
	Since       time.Time
	Children    []string
	Readmission *Readmission
}

func (i *Issue) SetChildrenWait(wait *ChildrenWait) {
	if held := i.ChildrenWait; wait != nil && held == nil {
		since := wait.Since
		i.ChildrenWaitedAt = &since
	}
	i.ChildrenWait = wait
}

func (i Issue) WaitsOnChildren() bool {
	return i.ChildrenWait != nil
}

func (i Issue) WaitHolds(task PlanTask, at phase.Phase) bool {
	wait := i.ChildrenWait
	return wait != nil && !wait.Owner.zero() && wait.Owner == task.ID && task.State == TaskRunning && wait.Start == at
}

func (i Issue) besidesChildrenWait(steps []RunningStep) []RunningStep {
	if i.ChildrenWait == nil {
		return steps
	}
	owner := i.ChildrenWait.Owner.String()
	return slices.DeleteFunc(steps, func(step RunningStep) bool { return step.Task == owner })
}

func ReturnsPastImplementing(held phase.Phase) bool {
	return held == phase.Testing || held == phase.Reviewing || held == phase.Step || held == phase.Accepting
}

type ParkedDecision struct {
	Issue     string
	Ref       string
	Decision  DecisionKind
	Actor     string
	At        time.Time
	Seq       int64
	Artifact  string
	Version   int
	ClaimedBy int64
	HeldBy    DeliveryHold
}

func (d ParkedDecision) Mark() DecisionMark {
	return DecisionMark{Ref: d.Ref, At: d.At, Issue: d.Issue, Decision: d.Decision, Actor: d.Actor, Seq: d.Seq,
		Artifact: d.Artifact, Version: d.Version}
}

func (m DecisionMark) Parked() ParkedDecision {
	return ParkedDecision{Issue: m.Issue, Ref: m.Ref, Decision: m.Decision, Actor: m.Actor, At: m.At, Seq: m.Seq,
		Artifact: m.Artifact, Version: m.Version}
}

type DeliveryHold struct {
	Claim    string
	Delivery string
}

func (i Issue) AwaitingPerson() bool { return i.Phase == phase.AwaitingPerson && i.Awaiting != nil }

func (i Issue) Answered() bool { return i.AwaitingPerson() && i.Awaiting.AnsweredAt != nil }
