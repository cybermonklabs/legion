package record

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

func ChangeUnmerged(at phase.Phase, hold *Hold) bool {
	from := at
	if at == phase.Held && hold != nil {
		from = hold.From
	}
	return from != phase.Verifying && from != phase.Done
}

func ChangeMerged(issue Issue) bool {
	if !ChangeUnmerged(issue.Phase, issue.Hold) {
		return true
	}
	return issue.OwnState == IssueVerifying || issue.OwnState == IssueDone
}

func NeedsUnrecorded[T any](tasks []T, needs func(T) []string) bool {
	if len(tasks) < 2 {
		return false
	}
	for _, task := range tasks {
		if len(needs(task)) > 0 {
			return false
		}
	}
	return true
}

func (p *StoredPlan) NeedsUnrecorded() bool {
	return p != nil && NeedsUnrecorded(p.Tasks, func(task PlanTask) []string { return task.Needs })
}

func SinksHold(issue Issue, stored *StoredPlan) ([]string, bool) {
	if stored == nil || ChangeMerged(issue) || !stored.NeedsUnrecorded() {
		return nil, false
	}
	if _, merges := stored.MergingTask(); merges {
		return nil, false
	}
	return stored.Sinks(), true
}

func PlanSinksWords(issue string, stored *StoredPlan, sinks []string) string {
	return fmt.Sprintf("Version %d of the plan of %s at generation %d holds %d tasks (%s) and records no needs for any of them. "+
		"This release takes an issue's merge "+
		"only from the one task of its plan that no task needs, so it cannot tell which task of this plan merges. Legion holds %s "+
		"and steps none of its work until its architect registers a new version of the plan (register_plan) that keeps every task "+
		"of version %d with its steps and no needs, even where the plan's document names needs for them, and adds one new task "+
		"that needs %s, so that new task alone is needed by no task. A later version can change only the text of a task that has "+
		"started, and nothing of a task that is done, so a version that gives one of them needs is refused. That version ends "+
		"the hold.",
		stored.Version.Version, issue, stored.Version.Generation, len(stored.Tasks), strings.Join(sinks, ", "), issue,
		stored.Version.Version, strings.Join(sinks, " and "))
}

func PlanSinksNoticeWords(words string) string {
	return words + " Until that version is registered, every completion this issue's agents send is refused " + PlanSinksHeldCode +
		", nothing of it is recorded, and each agent keeps its work and waits for the version."
}

const PlanSinksHeldCode = "PLAN_SINKS_HELD"

const PlanSinksHeldInstruction = "do not give up and keep your work: end this turn without completing, and send this same " +
	"completion again once the architect has registered the new version of the plan"

const PlanSinksWorkerCallInstruction = "This call changed nothing, and sending it again changes nothing while the hold " +
	"stands: keep your work, end this turn, and wait for the architect to register the version of the plan that ends the hold."

const PlanSinksArchitectCallInstruction = "This call changed nothing, and sending it again changes nothing while the hold " +
	"stands: the issue's architect registers the version of the plan that ends the hold first (register_plan)."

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
	case task.State == TaskDone && issue.OwnState == IssueVerifying && slices.Contains(line, phase.Merging):
		return phase.Verifying, nil
	}
	return at, hold
}

type HeldTask struct {
	Task    string
	From    phase.Phase
	Reason  HoldReason
	Role    claim.Role
	Stopped bool
}

func HeldTasks(issue Issue, stored *StoredPlan) []HeldTask {
	if stored == nil {
		return nil
	}
	merging, _ := stored.MergingTask()
	var held []HeldTask
	for _, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		at, hold := StandingOfTask(issue, task, Line(steps, task.Task == merging))
		if at != phase.Held || hold == nil {
			continue
		}
		held = append(held, HeldTask{Task: task.Task, From: hold.From, Reason: hold.Reason, Role: PlaceRoleAt(steps, task.Place),
			Stopped: task.State == TaskStopped})
	}
	return held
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

func ReturnStep(steps []phase.Phase, held phase.Phase) phase.Phase {
	if !ReturnsPastImplementing(held) {
		return held
	}
	implementing, at := slices.Index(steps, phase.Implementing), slices.Index(steps, held)
	if implementing < 0 || at <= implementing {
		return held
	}
	return steps[implementing+1]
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

type DeliveryHold struct {
	Claim    string
	Delivery string
}

func (i Issue) AwaitingPerson() bool { return i.Phase == phase.AwaitingPerson && i.Awaiting != nil }

func (i Issue) Answered() bool { return i.AwaitingPerson() && i.Awaiting.AnsweredAt != nil }
