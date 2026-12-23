package workflow

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const AwaitingChildren Phase = "awaiting_children"

const (
	TaskHeldForChildren  TaskState = "held_for_children"
	TaskAwaitingChildren TaskState = "awaiting_children"
)

const EffectAwaitChildren EffectKind = "await_children"

const (
	NoticeRetroHeld        = "retro-held"
	NoticeAwaitingChildren = "awaiting-children"
)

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

type RestingRoot struct {
	Key   string
	Steps []string
	Phase Phase
}

const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffRestingRoot     = "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

type retroHold struct {
	code   string
	names  string
	before string
}

func (st *stepping) holdsStart(t Task, movedBack bool, carried Handoff, reason string, ended Notice) bool {
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	if hold, ok := retroHoldOf(st.s, t); ok {
		t.RetroHeldMovedBack = movedBack
		st.holdRetro(ti, t, hold, ended)
		return true
	}
	if st.childrenHold(t, ended.Phase) {
		st.awaitChildren(ti, t, movedBack, carried, reason, ended)
		return true
	}
	if _, at := heldBefore(t); at && t.RetroHeldTold != nil {
		t.RetroHeldTold = nil
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
	return false
}

func retroHoldOf(s State, t Task) (retroHold, bool) {
	before, at := heldBefore(t)
	if !at {
		return retroHold{}, false
	}
	if code, names, holds := acceptanceHoldOf(s); holds {
		return retroHold{code: code, names: names, before: before}, true
	}
	return retroHold{}, false
}

// acceptanceHoldOf is the first of the three holds on the issue's acceptance, in R8's order, with
// the issues it names (the engine's acceptanceHeld): an issue beneath it still in the workflow
// (Beneath), a root that rests on its approval (Resting), an open Dispatch child (OpenChildren). It
// is the one reader of the holds: the retro's hold, the settle's sign-off pass and the sign-off
// event read them through it.
func acceptanceHoldOf(s State) (code, names string, holds bool) {
	switch {
	case len(s.Beneath) > 0:
		return signOffChildInWorkflow, strings.Join(s.Beneath, ", "), true
	case len(s.Resting) > 0:
		return signOffRestingRoot, restingNames(s.Resting), true
	case len(s.OpenChildren) > 0:
		return signOffChildOpen, openChildNames(s.OpenChildren), true
	}
	return "", "", false
}

func heldBefore(t Task) (string, bool) {
	switch t.Line[t.At-1].Phase {
	case Retro:
		return heldBeforeRetro, true
	case Merging:
		if !slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Retro }) {
			return heldBeforeMerge, true
		}
	}
	return "", false
}

func (st *stepping) holdRetro(ti int, t Task, hold retroHold, ended Notice) {
	t.State = TaskHeldForChildren
	tells := !slices.Contains(t.RetroHeldTold, hold.code)
	if tells {
		t.RetroHeldTold = append(slices.Clone(t.RetroHeldTold), hold.code)
		slices.Sort(t.RetroHeldTold)
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.tellEnded(ended)
	if tells {
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeRetroHeld, Task: t.ID, Place: t.At,
			Role: Implementer, Phase: Retro, Why: retroHeldWords(st.s.Issue, hold, t.RetroHeldMovedBack)}})
	}
}

func (st *stepping) childrenHold(t Task, from Phase) bool {
	s := st.s
	merged := s.PullRequest.State == PullRequestMerged && !s.PullRequest.MergedIntoIssueBase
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
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticeAwaitingChildren, Task: t.ID, Place: t.At,
		Role: Architect, Phase: from, Summary: carried.Summary, Verdict: carried.Verdict,
		Why: awaitingChildrenWords(s.Issue, t, cause, s.OpenChildren)}})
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
