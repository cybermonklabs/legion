package workflow

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const AwaitingChildren Phase = "awaiting_children"

const TaskAwaitingChildren TaskState = "awaiting_children"

const EffectAwaitChildren EffectKind = "await_children"

const NoticeAwaitingChildren = "awaiting-children"

type ChildrenWait struct {
	Owner    string
	Start    Phase
	Reason   string
	Since    core.Time
	Children []string
}

type OpenChild struct {
	Key    string
	Status string
	Cycle  string
}

const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

func (st *stepping) holdsStart(t Task, movedBack bool, carried Handoff, reason string, ended Notice) bool {
	if !st.childrenHold(t, ended.Phase) {
		return false
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	st.awaitChildren(ti, t, movedBack, carried, reason, ended)
	return true
}

func acceptanceHoldOf(s State) (code, names string, holds bool) {
	switch {
	case len(s.Beneath) > 0:
		return signOffChildInWorkflow, strings.Join(s.Beneath, ", "), true
	case len(s.OpenChildren) > 0:
		return signOffChildOpen, openChildNames(s.OpenChildren), true
	}
	return "", "", false
}

func (st *stepping) childrenHold(t Task, from Phase) bool {
	s := st.s
	merged := s.PullRequest.State == PullRequestMerged
	return len(s.OpenChildren) > 0 && openChildHolds(from) && openChildHolds(t.Line[t.At-1].Phase) && !merged &&
		s.ChildrenWait.Start == "" && len(s.Tasks) <= 1
}

func openChildHolds(p Phase) bool {
	switch p {
	case Planning, Implementing, Testing, Reviewing, StepPhase, Accepting:
		return true
	}
	return false
}

func (st *stepping) awaitChildren(ti int, t Task, movedBack bool, carried Handoff, reason string, ended Notice) {
	s := st.s
	step := t.Line[t.At-1]
	from := ended.Phase
	cause := heldCause(from, ended.Role, movedBack, ended.Why)
	var children []string
	for _, child := range s.OpenChildren {
		if !slices.Contains(children, child.Key) {
			children = append(children, child.Key)
		}
	}
	t.State = TaskAwaitingChildren
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.s.ChildrenWait = ChildrenWait{Owner: t.ID, Start: step.Phase, Reason: childrenWaitReason(s.Issue, cause, s.OpenChildren),
		Since: st.at, Children: children}
	st.s.ChildrenWaitedAt = st.at
	if slices.ContainsFunc(st.s.Runs, func(run Run) bool { return !run.BeforeWait }) {
		st.s.Runs = slices.Clone(st.s.Runs)
		for i := range st.s.Runs {
			st.s.Runs[i].BeforeWait = true
		}
	}
	st.emit(Effect{Kind: EffectAwaitChildren, Owe: Owe{Claim: claimOf(st.s, t, t.At), Role: step.Role, Task: t.ID, Place: t.At,
		Phase: step.Phase, MovedBack: movedBack, Report: carried, Reason: reason}, Notice: Notice{Why: cause}})
	verdict := carried.Verdict
	if testingRole(t, ended.Role) {
		verdict = ""
	}
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticeAwaitingChildren, Task: t.ID, Place: t.At,
		Role: Architect, Phase: from, Summary: carried.Summary, Verdict: verdict,
		Why: awaitingChildrenWords(s.Issue, t, cause, s.OpenChildren)}})
}

// testingRole says whether role works a step of t's line of the plan type testing, the tester's
// among them where the line names its type.
func testingRole(t Task, role string) bool {
	return role != "" && slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Role == role && step.Type == TypeTesting })
}

func childrenReturnPlace(t Task) int64 {
	switch t.Line[t.At-1].Phase {
	case Testing, Reviewing, StepPhase, Accepting:
	default:
		return t.At
	}
	implementing := int64(slices.IndexFunc(t.Line[:stepCount(t)], func(step LineStep) bool { return step.Phase == Implementing }))
	if implementing < 0 || t.At-1 <= implementing {
		return t.At
	}
	return implementing + 2
}

func claimOf(s State, t Task, place int64) string {
	step, _ := stepAt(t, place)
	if step.Phase == Retro && t.OwnersRetro {
		return s.OwnArchitect
	}
	return step.Claim
}
