package workflow

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// AwaitingChildren is the phase of a task whose start the issue's wait on its open children holds.
const AwaitingChildren Phase = "awaiting_children"

const (
	TaskHeldForChildren  TaskState = "held_for_children"
	TaskAwaitingChildren TaskState = "awaiting_children"
)

// EffectAwaitChildren names the start a wait on open children holds in place of owing it.
const EffectAwaitChildren EffectKind = "await_children"

// Notice kinds of a move that holds the start of the place it reaches.
const (
	NoticeRetroHeld        = "retro-held"
	NoticeAwaitingChildren = "awaiting-children"
)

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

type RestingRoot struct {
	Key   string
	Steps []string
	Phase Phase
}

// The three holds on an issue's acceptance, by their refusal codes, in the order the first that
// holds is read.
const (
	signOffChildInWorkflow = "SIGNOFF_CHILD_IN_WORKFLOW"
	signOffRestingRoot     = "SIGNOFF_RESTING_ROOT_IN_WORKFLOW"
	signOffChildOpen       = "SIGNOFF_CHILD_OPEN"
)

// retroHold is the hold on an issue's acceptance that holds its retro: its code and the issues it
// names, as its words name them.
type retroHold struct {
	code   string
	names  string
	before string
}

// holdsStart says whether the move that put t at its place holds the start there rather than
// entering it, and makes that hold; reason is the move's reason and ended its notice of the step it
// ended. A task that enters its retro enters a new run of it, whose holds its owner has not been
// told yet.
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

// retroHoldOf is the first of the three holds that holds the acceptance of t's issue where t has
// moved past its steps (heldBefore). The settle's sign-off pass and the sign-off event read the same
// holds (acceptanceHoldOf) before they move a task out of the owner's acceptance, so a task whose
// last step is the acceptance is held there; no report moves a task out of that step, since the
// architect's completion is refused, so every report's move past the steps is one the holds read.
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

// heldBefore says whether t stands at the place the pass of its last step moves it into, where the
// holds on the acceptance hold it (the engine's retroHeld at Walk.afterSteps), and what the hold
// holds it before: its retro, or, on the line of the retro beside the merge, which holds no retro
// place, its merge and its retro.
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

// holdRetro holds t at its retro, which starts nothing: the owner is told the step finished, and
// told the hold once for each hold and each run of the retro, since a later fact that finds the
// same hold tells nothing new, in the words of the move that entered the hold, which t carries
// (RetroHeldMovedBack, set by holdsStart from its move and kept by the settle's later tells).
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
		role := Implementer
		if step := t.Line[t.At-1]; step.Phase == Retro && step.Role != "" {
			role = step.Role
		} else if place := lastImplementation(t); place != 0 && t.Line[place-1].Role != "" {
			role = t.Line[place-1].Role
		}
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeRetroHeld, Task: t.ID, Place: t.At,
			Role: role, Phase: Retro, Why: retroHeldWords(st.s.Issue, hold, t.RetroHeldMovedBack)}})
	}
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
// names what the held start was for (heldCause), with the move's reason where a review's request
// for changes made it. The await_children effect carries the move's own reason (Owe.Reason), which
// the held task names, and that cause (Notice.Why), which names the record's wait, as main's engine
// did for its own held move (holdForChildren).
func (st *stepping) awaitChildren(ti int, t Task, movedBack bool, carried Handoff, reason string, ended Notice) {
	s := st.s
	step := t.Line[t.At-1]
	from := ended.Phase
	cause := heldCause(from, ended.Role, movedBack, ended.Why, reason)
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
// where its pull request has not merged (the engine's Walk.returnPlace): a held testing, reviewing,
// step or accepting comes back as the step right after the last step of the type implementation at
// or before its place (ImplementationBefore, read backward), whose round reads the children's
// merges. A held step of that type, a held start with no such step before it, and every other held
// start come back as themselves.
func childrenReturnPlace(t Task) int64 {
	switch t.Line[t.At-1].Phase {
	case Testing, Reviewing, StepPhase, Accepting:
	default:
		return t.At
	}
	implemented := int64(ImplementationBefore(int(t.At), true, func(place int) bool {
		return t.Line[place-1].Implements && isStepPlace(t, int64(place))
	}))
	if implemented == 0 || implemented == t.At {
		return t.At
	}
	return implemented + 1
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
