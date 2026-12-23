package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// AwaitingChildren is the phase of a task whose start the issue's wait on its open children holds.
const AwaitingChildren Phase = "awaiting_children"

const TaskAwaitingChildren TaskState = "awaiting_children"

// EffectAwaitChildren names the start a wait on open children holds in place of owing it.
const EffectAwaitChildren EffectKind = "await_children"

const NoticeAwaitingChildren = "awaiting-children"

// ChildrenWait is the issue's wait on its open Dispatch children; Start "" is no wait.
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

// holdsStart says whether the move that put t at its place holds the start there rather than
// entering it, and makes that hold; reason is the move's reason and ended its notice of the step it
// ended. A task that enters its retro enters a new run of it, whose holds its owner has not been
// told yet.
func (st *stepping) holdsStart(t Task, movedBack bool, carried Handoff, reason string, ended Notice) bool {
	if !st.childrenHold(t, ended.Phase) {
		return false
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	st.awaitChildren(ti, t, movedBack, carried, reason, ended)
	return true
}

// childrenHold says whether an open Dispatch child of the issue holds t's start at its place: a
// start of planning through accepting, or of step, out of one of them (from), on a pull request that
// has not merged as the issue's own. An open child binds no task, so it holds the start of a plan of
// one task alone, and a wait holds one start, so an issue that waits already holds no other.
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

// awaitChildren holds t's start at its place on the issue's wait on its open children. The moment
// of the wait outlives it: every run started before it ran up to a phase the wait stopped, and the
// return starts that work again on an entry of its own, so no such run reports its phase. The owner
// is told the wait in place of the step's end (ended), since no phase starts. The wait's reason
// names what the held start was for (heldCause). The await_children effect carries the move's own
// reason (Owe.Reason), which the held task names, and that cause (Notice.Why), which names the
// record's wait, as main's engine did for its own held move (holdForChildren).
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

// childrenReturnPlace is the place the return out of the wait takes the start held at t's place
// where its pull request has not merged: a held testing, reviewing, step or accepting after the
// implementer's step comes back as the first step after it, whose round reads the children's
// merges; every other held start comes back as itself.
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

// claimOf is the claim a start of t's step at place runs on: the line step's, but at the retro of a
// task whose owner does it, since no step of the task implements, the issue's own architect's.
func claimOf(s State, t Task, place int64) string {
	step, _ := stepAt(t, place)
	if step.Phase == Retro && t.OwnersRetro {
		return s.OwnArchitect
	}
	return step.Claim
}
