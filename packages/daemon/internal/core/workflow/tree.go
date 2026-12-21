package workflow

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/childwait"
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

const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

// holdsStart saves an otherwise eligible default start behind its actual child inputs.
func (st *stepping) holdsStart(t Task, movedBack bool, carried Handoff, reason string, ended Notice) bool {
	s := st.s
	to := t.Line[t.At-1].Phase
	terminal := to == Retro || to == Merging && !slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Retro })
	if terminal && s.ChildrenWait.Start == "" {
		merged := mergedToMain(s.PullRequest)
		if t.PullState != "" {
			merged = t.PullState == PullRequestMerged && !t.PullMergedIntoIssueBase
		}
		if _, _, holds := acceptanceHoldOf(s, merged); holds {
			ti, _ := taskIndex(s.Tasks, t.ID)
			st.tellEnded(ended)
			st.awaitChildren(ti, t, movedBack, carried, reason, ended, completionChildren(s))
			return true
		}
	}
	if !st.childrenHold(t, ended.Phase) {
		return false
	}
	ti, _ := taskIndex(s.Tasks, t.ID)
	st.awaitChildren(ti, t, movedBack, carried, reason, ended, s.OpenChildren)
	return true
}

// acceptanceHoldOf is the first of the holds on the issue's acceptance, in R8's order, with the
// issues it names: an issue beneath it still in the workflow (Beneath), then an open Dispatch child
// (OpenChildren). None holds where the issue's default task needs no child input (childwait.Needed).
// The settle's sign-off pass and the sign-off event read the holds through it.
func acceptanceHoldOf(s State, ownMerged bool) (code, names string, holds bool) {
	if !childwait.Needed(s.ExplicitPlan, ownMerged) {
		return "", "", false
	}
	if len(s.Beneath) > 0 {
		return signOffChildInWorkflow, strings.Join(s.Beneath, ", "), true
	}
	if len(s.OpenChildren) > 0 {
		return signOffChildOpen, openChildNames(s.OpenChildren), true
	}
	return "", "", false
}

func (st *stepping) childrenHold(t Task, from Phase) bool {
	s := st.s
	return len(s.OpenChildren) > 0 && childwait.StartPhase(string(from)) &&
		ChildCanHoldStart(s.ExplicitPlan, mergedToMain(s.PullRequest), s.ChildrenWait.Start != "", t.Line[t.At-1].Phase)
}

// ChildCanHoldStart is the rule for a start not yet owed. The shell calls it
// before reading open children at the remaining start doors.
func ChildCanHoldStart(explicitPlan, ownPullMerged, waiting bool, to Phase) bool {
	return childwait.Needed(explicitPlan, ownPullMerged) && !waiting && childwait.StartPhase(string(to))
}

// awaitChildren saves a start instead of entering its phase, on the issue's wait on open, its open
// children. A nonterminal return can repeat a prior step, so older runs cannot report across that
// wait. The wait's reason names what the held start was for (heldCause). The await_children effect
// carries the move's own reason (Owe.Reason), which the held task names, and that cause
// (Notice.Why), which names the record's wait, as main's engine did for its own held move
// (holdForChildren). The held start keeps the report, the reason and every report of a group
// (stepping.carry) the move would start with.
func (st *stepping) awaitChildren(ti int, t Task, movedBack bool, carried Handoff, reason string, ended Notice, open []OpenChild) {
	s := st.s
	step := t.Line[t.At-1]
	from := ended.Phase
	cause := heldCause(from, ended.Role, movedBack, ended.Why)
	var children []string
	for _, child := range open {
		if !slices.Contains(children, child.Key) {
			children = append(children, child.Key)
		}
	}
	t.State = TaskAwaitingChildren
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.s.ChildrenWait = ChildrenWait{Owner: t.ID, Start: step.Phase, Reason: childrenWaitReason(s.Issue, cause, open),
		Since: st.at, Children: children}
	if !childwait.TerminalPhase(string(step.Phase)) {
		st.s.ChildrenWaitedAt = st.at
		if slices.ContainsFunc(st.s.Runs, func(run Run) bool { return !run.BeforeWait }) {
			st.s.Runs = slices.Clone(st.s.Runs)
			for i := range st.s.Runs {
				st.s.Runs[i].BeforeWait = true
			}
		}
	}
	st.emit(Effect{Kind: EffectAwaitChildren, Owe: Owe{Claim: claimOf(st.s, t, t.At), Role: step.Role, Task: t.ID, Place: t.At,
		Phase: step.Phase, MovedBack: movedBack, Report: carried, Reason: reason, GroupReports: st.carry}, Notice: Notice{Why: cause}})
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticeAwaitingChildren, Task: t.ID, Place: t.At,
		Role: Architect, Phase: from, Summary: carried.Summary, Verdict: carried.Verdict,
		Why: awaitingChildrenWords(s.Issue, t, cause, open)}})
}

func completionChildren(s State) []OpenChild {
	if len(s.Beneath) == 0 {
		return s.OpenChildren
	}
	open := slices.Clone(s.OpenChildren)
	for _, key := range s.Beneath {
		if !slices.ContainsFunc(open, func(child OpenChild) bool { return child.Key == key }) {
			open = append(open, OpenChild{Key: key})
		}
	}
	return open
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
