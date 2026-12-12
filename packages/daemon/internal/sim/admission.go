package sim

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// This file holds the simulator's own admission rule: the value that says which issues hold one
// of the cap's slots, which waits give a slot back, and what a pass may start, with one value
// for each release of the record and one for the daemon's own rule.
//
// The rule is the simulator's own, and not the daemon's, because the daemon keeps a field only
// for a choice it still runs: it has dropped every branch its own rule does not take, so the
// choices the recorded releases made are no longer values the daemon can be given. The
// simulator therefore holds each of those choices itself, written out release by release from
// the record's own replay, so that a later change of the daemon moves no forecast of a recorded
// window. The daemon's own value (`main`) is the one rule read from the daemon's code
// (record.MainRule), field by field, with each choice the daemon now always makes stated below
// as a constant beside the code that makes it; a change of that code is meant to fail the test
// that drives the daemon and the simulator over one trace, and nothing else.
//
// The pass follows the daemon's own order (admit's promoteHolds): the waits of a started issue
// are judged first, then the slots that come back, and only then the line is walked and each
// candidate offered a slot, so a slot released at a pass is free at that pass. What a started
// issue gives its slot back for follows record.NeedsSlot, whose tree terms every rule shares,
// and blockers' waitsOf, and what the cap and the P0 bound let through follows admit's capHold
// with record's StartsOutsideCap and CapCounted. Under a rule that binds a slot past the review,
// as the daemon's own does, an issue keeps a slot in accepting, retro and merging only on a live
// binding of the approving review of its head and not while it is held before its retro
// (record.SlotRule.KeepsSlotAt), and no wait on a blocked_by link stands over it there
// (blockers' waitsOf).

// conflictPath is what a head that conflicts with its base does under a rule: the choice a
// release made, which the moves its record holds show.
type conflictPath string

const (
	// conflictMergeForward is the daemon's own: the issue keeps its phase and the base is merged
	// forward, the merger being asked past the review.
	conflictMergeForward conflictPath = "merge-forward"
	// conflictMovesBack moves the issue back to implementing as a conflict.
	conflictMovesBack conflictPath = "moves-back"
	// conflictChecksRed moves the issue back to implementing as red checks, release 19.57.3's
	// one path for a conflicting head.
	conflictChecksRed conflictPath = "checks-red"
	// conflictImplementerMergesForward keeps the phase in every phase and asks the implementer
	// at once to merge the base forward, accepting, retro and merging included.
	conflictImplementerMergesForward conflictPath = "implementer-merges-forward"
)

// The choices the daemon now always makes, which record.SlotRule holds no field for because the
// daemon runs no other branch of them. Each names the daemon's code that makes it, so that a
// reader of a run knows what the simulator's `main` ran and where to read it.
const (
	// alwaysChildrenWaitGivesBack: a started parent that waits on its open Dispatch children
	// gives its slot back for the wait, whatever rule it runs under; blockers' waitsOf adds
	// each open child of record.LineFacts.ChildWaits with no field to read.
	alwaysChildrenWaitGivesBack = true
	// alwaysRootWaitKeepsSlot: native waitsOf excludes person resumes, admitted
	// own-root architects before their gate ever opened, and queued carried roots.
	alwaysRootWaitKeepsSlot = true
	// alwaysChildrenWaitStopsPhase: an open Dispatch child of a parent whose phases have started
	// stops the phase under way and moves the parent into awaiting_children, which keeps no
	// slot, in place of each start the child holds, of planning through accepting
	// (record.OpenChildHolds), whatever the parent's design gate reads; the parent comes back as
	// the step its return takes (admit's childrenWaits, record's StartedParents and ReturnStep).
	// At admitted, an open child holds the first worker phase, as under the frozen
	// policies too (run.firstPhaseHold).
	// No other wait stops a phase. A blocked_by link stops none under any rule: the issue whose
	// slot that wait frees "goes on working and keeps its place in the line" (admit's
	// releaseSlotsForWaits). An ask stops none either: the daemon moves the issue into
	// awaiting_person, a phase move the record holds, so the work the run plays already ends
	// where the ask opened (workflow's ask.go, record.StandsAt).
	alwaysChildrenWaitStopsPhase = true
	// alwaysOpenChildHoldsAcceptance: an open Dispatch child of an issue, and a root of any tree
	// resting on its approval, hold the issue's acceptance (record's acceptanceHeld, read by
	// workflow's close_root.go and retro_hold.go).
	alwaysOpenChildHoldsAcceptance = true
	// alwaysMergesForward: a head that conflicts with its base keeps its phase while the base is
	// merged forward (workflow's merge_forward.go, classify's decisions.go).
	alwaysMergesForward = conflictMergeForward
	// neverReleasesAtReady: no slot goes back at the merger's ready mark. The daemon keeps a
	// slot in merging only on the binding of the approval of the issue's head, which the merge
	// ends and the mark does not (record.SlotRule.KeepsSlotAt, workflow's closeMerged and
	// enterVerifying).
	neverReleasesAtReady = false
	// alwaysRetroAfterClose: the close of an issue whose newest run started and had no retro
	// opens that retro after the close (workflow's retroAtClose, in retro.go and linger.go).
	alwaysRetroAfterClose = true
	// alwaysRetroBesideMerge: the pass of a task's last step moves the issue into merging and
	// starts the merger, and the retro runs beside it as a task of no phase, which neither the
	// merge nor the close waits for (#6689: workflow's giveRetroBesideMerge and
	// Walk.RetroBesideMerge, record.RunRetro.RetroBesideMerge).
	alwaysRetroBesideMerge = true
	// alwaysDefersConflictForRound: a confirmed conflict in testing or reviewing leaves the
	// round to go on at the conflicting head (classify's ConflictDefersForRound).
	alwaysDefersConflictForRound = true
	// alwaysCriteriaJoinsGate: a criteria row a tree root's architect registered joins the steps
	// the tree's design gate waits on, where the deployment gates spec and not criteria
	// (record.TreeSteps and JoinsByRegistration, which record.TreeGate.Required reads), so a
	// person's approval of that document holds the tree's first worker phases as the spec's
	// does. The four frozen v26 policies also join registered criteria; the v19..v22
	// policies gate on the deployment's steps alone.
	alwaysCriteriaJoinsGate = true
	// alwaysReadmissionReleasesTree: the re-admission of a tree's own root gives back every slot
	// an issue of its tree holds and clears the mark of each release for a wait of it (admit's
	// releaseTreeSlots, from readmit, since #5303). That finds something only where a pause of the
	// project held the passes that would have given those slots back while the tree stood
	// stopped. The four frozen v26 policies do this too; release 22.14.1 instead
	// leaves the stopped tree holding its old slots (run.releaseReadmittedTree).
	alwaysReadmissionReleasesTree = true
	// alwaysVerifyingChildClosed: record.ChildOpen excludes a child in verifying,
	// as do the frozen v26.108.2 and later policies: its work merged and only its close waits.
	alwaysVerifyingChildClosed = true
)

// pastReviewSlotPhase says whether a slot at at needs a live binding under a rule that binds
// past the review: accepting, retro and merging (record.PastReviewSlotPhase). The simulator
// holds this set itself, beside the other fixed choices, so those phases stay the same whatever
// the daemon's helper later names.
func pastReviewSlotPhase(at phase.Phase) bool {
	return at == phase.Accepting || at == phase.Retro || at == phase.Merging
}

// priorityP0 is the priority an issue admission starts outside the cap stands at, the one
// Dispatch resolved for it where the window holds one and its own otherwise (IssueState.Priority,
// record.Issue.StartsNow).
const priorityP0 = "P0"

// The simulator's board-rank and priority-banded line orders. The v19..v22 frozen
// policies use rank; the first three v26 policies use priority-first. The frozen
// v26.134.1 policy reads retained Dispatch rank decisions instead.
const (
	lineByRank          = "rank"
	lineByPriorityFirst = "priority-first"
)

// slotRule is one rule of which issues hold one of the cap's admission slots and how the waiting
// line gives them out. It is a value with a name: a run names one and every pass of that run is
// decided by it, so two runs under two rules can run at once in one process.
type slotRule struct {
	// name is the rule's name, the word a caller picks it by.
	name string
	// order is the name of the priority rule the line of this rule ran in, which a forecast
	// of a window this rule recorded runs under (R5: the rule that its daemon ran).
	order string
	// keepsSlotIn is every phase in which an issue the daemon has started keeps its slot. A
	// phase it leaves out holds none, and a start of such a phase waits for no slot.
	keepsSlotIn []phase.Phase
	// bindsPastReview says whether an issue keeps its slot in accepting, retro and merging only
	// on a live binding of the approving review of its head, and none while it is held before
	// its retro, with no wait on a blocked_by link standing over it in those phases
	// (record.SlotRule.BindsPastReview, KeepsSlotAt; blockers' waitsOf). The run writes the
	// binding at the end of a review the record shows ending in that approval, owes the slot
	// then and again at the release of a parent held before its retro, and ends the binding at
	// the merge, at a leave and at a pull request of another number (run.bindAt).
	bindsPastReview bool
	// linkWaitGivesBack says whether a started issue that waits on an unfinished blocked_by link
	// gives its slot back for the wait, and childrenWaitGivesBack whether a started parent that
	// waits on its open children does.
	linkWaitGivesBack     bool
	childrenWaitGivesBack bool
	// rootWaitKeepsSlot enables native root-wait and carried-root promotion state:
	// person resumes, own-root architects before every required gate has ever opened,
	// and queued roots carrying their old tree's row keep their slots through waits.
	// It also enables promotion, native status writes, handover and label wakes, and
	// refusal of missing initial handover history. Release 19.57.3 had no waitsOf and
	// gave no slot back for either wait; its hypothetical waits override keeps that distinction.
	rootWaitKeepsSlot bool
	// childrenWaitStopsPhase says whether a started parent's wait on its open children stops
	// the work under way: where it does, the parent moves out of its phase and what is left of
	// its work starts again from where it stopped when it comes back. It is also what makes an
	// open child hold a parent whose phases have started at all: under a rule where it stops
	// none, as under the v19..v22 policies, an open child holds only the first worker
	// phase of a parent standing at admitted (run.holdsStarted). A wait on a link stops the work of no
	// rule (alwaysChildrenWaitStopsPhase). A genuine wait on a person runs as an explicit
	// awaiting_person piece, not as a generic hold of a standing ask.
	childrenWaitStopsPhase bool
	// criteriaJoinsGate says whether a criteria row a tree root's architect registered joins the
	// steps the tree's design gate waits on, where the deployment gates spec and not criteria
	// (gateAt). The run reads each gate against the rows the record shows, so under a rule that
	// joins it the row holds the first worker phases of the tree as a gated step's does.
	criteriaJoinsGate bool
	// openChildHoldsAcceptance says whether a child of an issue that is still open holds the
	// issue's acceptance. The run reads the acceptance the record shows, so the field says which
	// of the two the window's own moves were recorded under.
	openChildHoldsAcceptance bool
	// verifyingChildClosed says a child whose work merged and whose close waits no longer
	// holds its parent (record.ChildOpen at main and the later frozen v26 policies).
	verifyingChildClosed bool
	// conflict is what a head that conflicts with its base does under the rule. The run reads
	// the moves the record shows, so the field says which path those moves were recorded under.
	conflict conflictPath
	// releaseAtReady says whether an issue in merging gives its slot back at the merger's ready
	// mark, the completion of the merger's own work while the issue waits for the merge itself.
	// It is read only under a rule that keeps a slot in merging.
	releaseAtReady bool
	// startsNow says whether an issue the line reads as P0 starts outside the cap and holds its
	// slot there: the cap then counts the holders below P0 alone, and the P0 bound in force
	// limits how many P0 issues hold a slot at once.
	startsNow bool
	// retroAfterClose says whether the close of an issue whose newest run started and had no
	// retro opens that retro after the close, retroBesideMerge whether the pass of a task's
	// last step starts the merge with the retro beside it rather than on its path.
	// conflictDefersForRound selects coarse round-end conflict deferral in testing or
	// reviewing only for legacy rules. The four frozen v26 profiles report native
	// deferral as a recorded choice and act on qualified reads and native phase entries.
	// The run reads the work the record shows, so each says which choice that record
	// was written under.
	retroAfterClose        bool
	retroBesideMerge       bool
	conflictDefersForRound bool
	// retroByRun reads the persisted line of each recorded run, rather than treating a
	// release's default for new runs as a fact about carried and legacy runs.
	retroByRun bool
	// dispatchRank requires an independently retained native rank state at a pass.
	// An absent state is not the explicit no-route fallback.
	dispatchRank bool
	// conflictDefersRunningChecks says a conflict read with checks still running
	// defers a merge-forward request (fca92741 classify/decisions.go:1578-1602).
	conflictDefersRunningChecks bool
	// conflictByBaseRules selects complete native event-driven conflict handling,
	// including confirmation and actual phase entries as well as ConflictNeedsMerge's
	// merging, technical-review and merge-next branches.
	conflictByBaseRules bool
	// acceptanceMergeByLastStep selects C/D's trailing LineSteps predicate.
	// A/B instead ask whether the first accepting is immediately followed by retro.
	acceptanceMergeByLastStep bool
	// conflictTaskPlacement reads B/C/D's task rank; A reads phase positions.
	conflictTaskPlacement bool
	// readmissionReleasesTree says whether the re-admission of a tree's own root while the
	// project is paused gives back every slot of its tree at once, rather than leaving the tree
	// to come back holding them (run.releaseReadmittedTree).
	readmissionReleasesTree bool
	// cap is the most slots the rule gives below P0 and p0Bound the most P0 issues that hold one
	// outside the cap at once, each nil where the rule reads the window's own in force at the
	// pass.
	cap     *int
	p0Bound *int
	// signals is the mode in which a pass admits a start below P0 by the signals, and limits the
	// limit set on each signal by name; a signal with no limit holds nothing.
	signals signals.Mode
	limits  map[string]float64
}

// LineOrder is an admission rule that names the priority rule its own line ran in: what a
// forecast of a window that rule recorded orders its line by (R5). A rule that names none, as
// a rule of a caller's own does, leaves the caller to name one.
type LineOrder interface {
	LineOrder() string
}

// LineOrder is the priority rule r's line ran in.
func (r slotRule) LineOrder() string { return r.order }

// keepsSlot says whether an issue standing at at keeps one of the cap's slots under r.
func (r slotRule) keepsSlot(at phase.Phase) bool { return slices.Contains(r.keepsSlotIn, at) }

// keepsSlotAt says whether the issue state keeps one of the cap's slots where it stands under r:
// its phase keeps one, and, under a rule that binds a slot past the review, in accepting, retro
// and merging only a live binding of the approval of its head does, which a parent held before
// its retro keeps none for (record.SlotRule.KeepsSlotAt).
func (r slotRule) keepsSlotAt(state IssueState) bool {
	if !r.keepsSlot(state.Phase) {
		return false
	}
	if !r.bindsPastReview || !pastReviewSlotPhase(state.Phase) {
		return true
	}
	return state.Bound && !state.HeldForChildren
}

// linkWaitHolds says whether an unfinished blocked_by link can hold an issue standing at at.
// A rule that binds a slot past the review reads no such wait in accepting, retro or merging
// (blockers' waitsOf). Past admitted, run.waitingOn also requires linkWaitGivesBack: a rule that
// keeps the slot counts no link wait of a started issue, so it holds no later phase start.
func (r slotRule) linkWaitHolds(at phase.Phase) bool {
	return !r.bindsPastReview || !pastReviewSlotPhase(at)
}

// WaitStopsPhase answers whether a wait of the kind wait stops the work under way under r. An
// open child of a started parent does under a rule that says so, by the move into
// awaiting_children; no other wait of any rule does, because the daemon stops no work for them
// (alwaysChildrenWaitStopsPhase).
func (r slotRule) WaitStopsPhase(wait string) bool {
	return wait == WaitChildren && r.childrenWaitStopsPhase
}

// Pass answers the slots that come back at p and the issues of the line that start, in the
// daemon's own order: each holder is judged first and the slots that come back are named, then
// the line is walked and each candidate offered a slot against the holders that are left.
//
// A holder gives its slot back where its tree has stopped (IssueState.TreeStopped, record's
// NeedsSlot, whose tree terms every rule shares), where it stands where the rule keeps it none
// (keepsSlotAt: a phase keeping none, or, under a rule that binds a slot past the review, a
// phase past the review with no live binding or a parent held before its retro), where the
// rule gives it back at the merger's ready mark and the mark has come, or where it waits on
// another issue through a wait the rule gives the slot back for. A candidate that holds a slot
// already, or that stands where it would keep none, takes nothing from the cap and so is never
// held by it. Any other candidate the line reads as P0 starts outside the cap
// under a rule that says so, while fewer P0 issues than the bound in force hold a slot, or
// always where no bound is in force. Every other candidate starts while the holders the cap
// counts leave a slot free, which under a rule that admits by signals is the ceiling, with each
// signal that has a limit under it. A cap that admits nothing starts nothing at all.
func (r slotRule) Pass(p Pass) Decision {
	var decision Decision
	capped, urgent := 0, 0
	for _, state := range p.Holding {
		switch {
		case r.givesBack(state):
			decision.Release = append(decision.Release, state.Key)
		case r.startsOutsideCap(state):
			urgent++
		default:
			capped++
		}
	}
	return r.offerLine(p, capped, urgent, decision)
}

// promote offers another native promotion round after a tree opens. Releases run once before
// all rounds, so every row still held counts here even if the newly opened work waits on a link.
func (r slotRule) promote(p Pass) Decision {
	capped, urgent := 0, 0
	for _, state := range p.Holding {
		if r.startsOutsideCap(state) {
			urgent++
		} else {
			capped++
		}
	}
	return r.offerLine(p, capped, urgent, Decision{})
}

// offerLine shares the cap, P0 and signal judgement across the initial and later native rounds.
func (r slotRule) offerLine(p Pass, capped, urgent int, decision Decision) Decision {
	ceiling := r.ceiling(p)
	if ceiling <= 0 {
		return decision
	}
	bound := r.bound(p)
	// What the rule decides of a candidate below P0 depends, within one pass, on how many
	// holders the cap counts alone, so each count is decided once; and the signals are read
	// only where a decision reads them (signals.Decide), the first time one does.
	var snapshot signals.Snapshot
	read, decided, lets := false, -1, false
	for _, state := range p.Line {
		takes := !state.Slot && r.keepsSlotAt(state)
		switch {
		case !takes:
		case r.startsOutsideCap(state):
			if bound > 0 && urgent >= bound {
				continue
			}
			urgent++
		default:
			if capped != decided {
				if !read && r.signals != signals.Off && p.Kind != PassTick && capped < ceiling {
					snapshot, read = holdingOnly(r.snapshot(p)), true
				}
				decided, lets = capped, r.lets(p.Kind, snapshot, capped, ceiling)
			}
			if !lets {
				continue
			}
			capped++
		}
		decision.Start = append(decision.Start, Start{Key: state.Key, Slot: takes})
	}
	return decision
}

// recordedChoices reports the work-shaping choices of the selected policy: child
// acceptance holds, conflict path and round/check deferral, retro after close and
// beside merge (including per-run selection), and the rank source. The run applies
// those choices to retained work and inputs; the output names them for the reader (R3).
func (r slotRule) recordedChoices() []RecordedChoice {
	retroBeside := strconv.FormatBool(r.retroBesideMerge)
	if r.retroByRun {
		retroBeside = "per-run"
	}
	choices := []RecordedChoice{
		{Choice: "openChildHoldsAcceptance", Value: strconv.FormatBool(r.openChildHoldsAcceptance)},
		{Choice: "conflictPath", Value: string(r.conflict)},
		{Choice: "retroAfterClose", Value: strconv.FormatBool(r.retroAfterClose)},
		{Choice: "retroBesideMerge", Value: retroBeside},
		{Choice: "conflictDefersForRound", Value: strconv.FormatBool(r.conflictDefersForRound)},
	}
	if r.conflictDefersRunningChecks {
		choices = append(choices, RecordedChoice{Choice: "conflictDefersRunningChecks", Value: "true"})
	}
	if r.dispatchRank {
		choices = append(choices, RecordedChoice{Choice: "rankSource", Value: "dispatch-decision"})
	}
	return choices
}

// NextDeadline is the earliest moment at which a signal r sets a limit on would next cross it
// with no new fact of the window: the pass a rule that admits by signals asks for, so that a
// start held only by a signal is made when the signal falls rather than at the next fact. A
// rule that admits by no signal asks for none.
func (r slotRule) NextDeadline(p Pass) time.Time {
	if r.signals == signals.Off {
		return time.Time{}
	}
	var crossings []signals.Crossing
	for _, name := range signals.Names() {
		limit, set := r.limits[name]
		if !set {
			continue
		}
		if moment, due := p.Signals.Next(name, limit); due {
			crossings = append(crossings, signals.Crossing{Signal: name, At: moment})
		}
	}
	earliest, due := signals.Earliest(crossings)
	if !due {
		return time.Time{}
	}
	return earliest.At
}

// givesBack says whether the slot of the holder state comes back at the pass. Tree and phase
// releases take precedence over the native wait exclusions. Those exclusions keep a row for
// either kind of issue wait, without changing start eligibility or slot demand. A link wait
// gives none back where no such wait stands under r (linkWaitHolds), whatever the run read.
func (r slotRule) givesBack(state IssueState) bool {
	switch {
	case state.TreeStopped, !r.keepsSlotAt(state):
		return true
	case r.releaseAtReady && state.Phase == phase.Merging && state.Ready:
		return true
	case r.rootWaitKeepsSlot && state.WaitKeepsSlot:
		return false
	case state.WaitKind == WaitLink:
		return r.linkWaitGivesBack && r.linkWaitHolds(state.Phase)
	case state.WaitKind == WaitChildren:
		return r.childrenWaitGivesBack
	}
	return false
}

// startsOutsideCap says whether the issue state starts outside the cap and holds its slot there
// under r: the rule starts a P0 issue outside the cap and the line reads this one as P0.
func (r slotRule) startsOutsideCap(state IssueState) bool {
	return r.startsNow && state.Priority == priorityP0
}

// ceiling is the most slots the rule gives below P0 at p: its own where its name gave one, and
// the cap the window holds in force otherwise.
func (r slotRule) ceiling(p Pass) int {
	if r.cap != nil {
		return *r.cap
	}
	return p.Cap
}

// bound is the most P0 issues that hold a slot outside the cap at once at p: the rule's own
// where its name gave one, and the window's in force otherwise. Zero is no bound in force, under
// which every P0 issue that waits only for a slot starts.
func (r slotRule) bound(p Pass) int {
	if r.p0Bound != nil {
		return *r.p0Bound
	}
	return p.P0Bound
}

// lets says whether a candidate below P0 that takes one of the cap's slots may take one, given
// the holders the cap counts and the cap as a ceiling: the rule's own mode of admission by
// signals decides it, and under Off that is the cap alone.
func (r slotRule) lets(kind PassKind, snapshot signals.Snapshot, capped, ceiling int) bool {
	return signals.Decide(r.signals, signalPassKind(kind), snapshot, capped, ceiling).Lets()
}

// snapshot is what the pass reads of the signals under r: the value the run read of each signal
// r sets a limit on, with that limit. A signal r sets no limit on is left out, since it holds
// no start.
func (r slotRule) snapshot(p Pass) signals.Snapshot {
	snapshot := signals.Snapshot{Mode: r.signals, At: p.At, Readings: make(map[string]signals.Reading, len(r.limits))}
	for _, name := range signals.Names() {
		limit, set := r.limits[name]
		if !set {
			continue
		}
		snapshot.Readings[name] = signals.Reading{Value: p.Signals.Value(name), Limit: &limit}
	}
	return snapshot
}

// holdingOnly is s with only the readings of the signals that hold a start. What signals.Decide
// reads of a snapshot is whether a signal holds one (Snapshot.Holding), so it decides the same
// on this one, and a pass that offers each candidate of its line a slot works out which signals
// hold once.
func holdingOnly(s signals.Snapshot) signals.Snapshot {
	held := signals.Snapshot{Mode: s.Mode, At: s.At}
	for _, name := range s.Holding() {
		if held.Readings == nil {
			held.Readings = make(map[string]signals.Reading, 1)
		}
		held.Readings[name] = s.Readings[name]
	}
	return held
}

// signalPassKind is the kind of pass as the signals judge it: a start below P0 is admitted by
// signals at the pass of a fact and at the pass of a signal's deadline, and never at the tick.
func signalPassKind(kind PassKind) signals.PassKind {
	switch kind {
	case PassTick:
		return signals.PassTick
	case PassDeadline:
		return signals.PassDeadline
	}
	return signals.PassEvent
}

// everyWorkflowPhase is every phase an issue the daemon had started stood in until it was done
// under release 19.57.3: the phases a rule that keeps a started issue's slot through the whole
// of its work keeps one in. The phase step came after the v19..v22 policies;
// frozen v26.108.2 and later policies keep a slot in it.
func everyWorkflowPhase() []phase.Phase {
	return []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing,
		phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging, phase.Held}
}

// beforeTheStepPhase is the phases releases 20.25.1, 20.42.5 and 22.14.1 kept a slot in: no slot
// past the review and none during a wait on another issue, and no phase `step`, which came after
// them.
func beforeTheStepPhase() []phase.Phase {
	return []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing,
		phase.Testing, phase.Reviewing, phase.Held}
}

// windowTwoRule is the rule release 19.57.3 ran: a started issue keeps its slot in every phase
// of the workflow until the merger's ready mark inside merging, which that release's
// awaiting_merge was; no wait on another issue gives the slot back, and no link holds a later
// start once worker phases have begun; red checks, that release's one path for a conflicting
// head, move the issue back to implementing; no open child stops a started parent's phase or
// holds its acceptance, as in every release before #4592's; no P0
// issue starts outside the cap, as before #5488's; no close opens a retro after it, as before
// #5630's; a conflict in testing or reviewing is acted on there as in any earlier phase, as
// before #6233's; a tree's design gate waits on the steps the deployment gates alone, with no
// criteria row joining them, as before #3995's; and a root admitted again while its project is
// paused leaves its tree holding its old slots, as before #5303's.
func windowTwoRule() slotRule {
	return slotRule{
		name:                     "legion-v19.57.3",
		order:                    lineByRank,
		keepsSlotIn:              everyWorkflowPhase(),
		bindsPastReview:          false,
		linkWaitGivesBack:        false,
		childrenWaitGivesBack:    false,
		rootWaitKeepsSlot:        false,
		childrenWaitStopsPhase:   false,
		criteriaJoinsGate:        false,
		openChildHoldsAcceptance: false,
		verifyingChildClosed:     false,
		conflict:                 conflictChecksRed,
		releaseAtReady:           true,
		startsNow:                false,
		retroAfterClose:          false,
		retroBesideMerge:         false,
		conflictDefersForRound:   false,
		readmissionReleasesTree:  false,
	}
}

// windowOneRule is the rule releases 20.25.1 and 20.42.5 ran: the slot choices the daemon still
// makes — no slot past the review and none during a wait on another issue — and a head that
// conflicts with its base moving back to implementing, where the daemon now keeps the phase and
// merges the base forward. Its other choices are those of every release before #3995's, #4592's,
// #5303's, #5488's, #5630's and #6233's.
func windowOneRule() slotRule {
	return slotRule{
		name:                     "legion-v20.42.5",
		order:                    lineByRank,
		keepsSlotIn:              beforeTheStepPhase(),
		bindsPastReview:          false,
		linkWaitGivesBack:        true,
		childrenWaitGivesBack:    true,
		rootWaitKeepsSlot:        true,
		childrenWaitStopsPhase:   false,
		criteriaJoinsGate:        false,
		openChildHoldsAcceptance: false,
		verifyingChildClosed:     false,
		conflict:                 conflictMovesBack,
		releaseAtReady:           false,
		startsNow:                false,
		retroAfterClose:          false,
		retroBesideMerge:         false,
		conflictDefersForRound:   false,
		readmissionReleasesTree:  false,
	}
}

// windowThreeRule is the rule release 22.14.1 ran: those same slot choices, and the conflict
// path of #4464 without #4979's — a conflicting head keeps its phase in every phase, accepting,
// retro and merging included, and the implementer is asked at once to merge the base forward,
// where the daemon now leaves a conflict past the review to wait for merging and asks the merger
// there. Its other choices are those of every release before #3995's, #4592's, #5303's, #5488's,
// #5630's and #6233's.
func windowThreeRule() slotRule {
	return slotRule{
		name:                     "legion-v22.14.1",
		order:                    lineByRank,
		keepsSlotIn:              beforeTheStepPhase(),
		bindsPastReview:          false,
		linkWaitGivesBack:        true,
		childrenWaitGivesBack:    true,
		rootWaitKeepsSlot:        true,
		childrenWaitStopsPhase:   false,
		criteriaJoinsGate:        false,
		openChildHoldsAcceptance: false,
		verifyingChildClosed:     false,
		conflict:                 conflictImplementerMergesForward,
		releaseAtReady:           false,
		startsNow:                false,
		retroAfterClose:          false,
		retroBesideMerge:         false,
		conflictDefersForRound:   false,
		readmissionReleasesTree:  false,
	}
}

// mainRuleFrom is the daemon's own rule as the simulator runs it, read from the value the daemon
// is built with: the phases that keep a slot, whether an issue keeps one past the review only on
// the binding of an approval of its head, whether a link wait gives the slot back, whether a P0
// issue starts outside the cap and the mode it admits by signals in are read from main itself,
// so a change of any of them in the daemon changes the rule the simulator runs; every other
// choice is one the daemon now always makes, stated above as a constant with the code that
// makes it.
//
// The order of the line that main also names (record.SlotRule.Order, the work that came back
// first and the rest by rank, banded by the priority the daemon's line always bands by) is the
// rule's own line order, `priority-first`: a run orders its line by the priority rule it
// names, and a forecast of a window under the rule its daemon ran takes that order from the
// rule itself (LineOrder). The v19..v22 frozen policies instead use rank.
func mainRuleFrom(main record.SlotRule) slotRule {
	return slotRule{
		name:                     main.Name,
		order:                    lineByPriorityFirst,
		keepsSlotIn:              slices.Clone(main.KeepsSlotIn),
		bindsPastReview:          main.BindsPastReview,
		linkWaitGivesBack:        main.LinkWaitGivesBack,
		childrenWaitGivesBack:    alwaysChildrenWaitGivesBack,
		rootWaitKeepsSlot:        alwaysRootWaitKeepsSlot,
		childrenWaitStopsPhase:   alwaysChildrenWaitStopsPhase,
		criteriaJoinsGate:        alwaysCriteriaJoinsGate,
		openChildHoldsAcceptance: alwaysOpenChildHoldsAcceptance,
		verifyingChildClosed:     alwaysVerifyingChildClosed,
		conflict:                 alwaysMergesForward,
		releaseAtReady:           neverReleasesAtReady,
		startsNow:                main.StartsNow,
		retroAfterClose:          alwaysRetroAfterClose,
		retroBesideMerge:         alwaysRetroBesideMerge,
		conflictDefersForRound:   alwaysDefersConflictForRound,
		readmissionReleasesTree:  alwaysReadmissionReleasesTree,
		signals:                  main.Signals,
	}
}

// with is r as the parameters a rule's name gave change it: the cap, the P0 bound, which waits
// give the slot back, the mode of admission by signals and the limit on each signal. It refuses
// a value the rule cannot take, and a limit set under a rule that admits by no signal, which
// would decide nothing.
func (r slotRule) with(given Params) (AdmissionRule, error) {
	if value, ok := given["cap"]; ok {
		slots, err := wholeAtLeast(value, "cap", 0)
		if err != nil {
			return nil, err
		}
		r.cap = &slots
	}
	if value, ok := given["p0bound"]; ok {
		bound, err := wholeAtLeast(value, "p0bound", 1)
		if err != nil {
			return nil, err
		}
		r.p0Bound = &bound
	}
	if value, ok := given["waits"]; ok {
		link, children, err := waitsGivingBack(value)
		if err != nil {
			return nil, err
		}
		r.linkWaitGivesBack, r.childrenWaitGivesBack = link, children
	}
	if value, ok := given["signals"]; ok {
		mode, err := modeNamed(value)
		if err != nil {
			return nil, err
		}
		r.signals = mode
	}
	limits, err := limitsGiven(given)
	if err != nil {
		return nil, err
	}
	if len(limits) > 0 {
		if r.signals == signals.Off {
			return nil, fmt.Errorf("it sets a limit on %s and admits by no signal; give signals=ceiling",
				list(slices.Sorted(maps.Keys(limits))))
		}
		r.limits = limits
	}
	return r, nil
}

// wholeAtLeast is the whole number of at least least that the parameter name was given, or the
// refusal of a value that is none.
func wholeAtLeast(value, name string, least int) (int, error) {
	whole, err := strconv.Atoi(value)
	if err != nil || whole < least {
		return 0, fmt.Errorf("%s is %q, not a whole number of %d or more", name, value, least)
	}
	return whole, nil
}

// waitsGivingBack is which waits on another issue give the slot back under a rule whose name
// gives `waits`: `none`, `link`, `children` or `link,children`, in either order. The parts are
// separated by a comma because a `+` separates the parameters of a name.
func waitsGivingBack(value string) (link, children bool, err error) {
	if value == "none" {
		return false, false, nil
	}
	for part := range strings.SplitSeq(value, ",") {
		switch part {
		case WaitLink:
			link = true
		case WaitChildren:
			children = true
		default:
			return false, false, fmt.Errorf("waits is %q; it names none, link, children or link,children", value)
		}
	}
	return link, children, nil
}

// modeNamed is the mode of admission by signals that value names: the modes the daemon's own
// signals package has, which are the modes a run can be asked for.
func modeNamed(value string) (signals.Mode, error) {
	switch value {
	case "off":
		return signals.Off, nil
	case string(signals.Ceiling):
		return signals.Ceiling, nil
	}
	return "", fmt.Errorf("signals is %q; it names off or ceiling", value)
}

// limitsGiven is the limit set on each signal by the parts `limit.<signal>=<value>` of a rule's
// name, refusing a value that is no number and one outside the signal's own range
// (signals.CheckLimit).
func limitsGiven(given Params) (map[string]float64, error) {
	var limits map[string]float64
	for _, name := range signals.Names() {
		value, ok := given["limit."+name]
		if !ok {
			continue
		}
		limit, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, fmt.Errorf("the limit of %s is %q, which is no number", name, value)
		}
		if err := signals.CheckLimit(name, limit); err != nil {
			return nil, err
		}
		if limits == nil {
			limits = make(map[string]float64, len(signals.Names()))
		}
		limits[name] = limit
	}
	return limits, nil
}

// admissionParams is the parameters every admission rule takes in its name, the ones the spec's
// R1 gives: the cap, the P0 bound, which waits give the slot back, and admission by signals with
// a limit for each signal of R11.
func admissionParams() []Param {
	params := []Param{
		{Name: "cap", Doc: "the most slots below P0 the rule gives at once, in place of the window's own cap"},
		{Name: "p0bound", Doc: "the most P0 issues holding a slot outside the cap, in place of the window's own bound"},
		{Name: "waits", Doc: "which waits on another issue give the slot back: none, link, children or link,children"},
		{Name: "signals", Doc: "how a start below P0 is admitted by the signals: off or ceiling"},
	}
	for _, name := range signals.Names() {
		params = append(params, Param{
			Name: "limit." + name,
			Doc:  "the limit at which the " + name + " signal holds a start below P0",
		})
	}
	return params
}

func init() {
	for _, each := range []struct {
		doc  string
		read func() slotRule
	}{
		{
			doc:  "release 19.57.3: a slot kept in every phase until the merger's ready mark, no wait giving it back, red checks for a conflicting head",
			read: windowTwoRule,
		},
		{
			doc:  "releases 20.25.1 and 20.42.5: no slot past the review, a link or children wait giving it back, a conflicting head moved back to implementing",
			read: windowOneRule,
		},
		{
			doc:  "release 22.14.1: those slot choices, and a conflicting head whose implementer merges the base forward at once in every phase",
			read: windowThreeRule,
		},
		{doc: "release 26.39.2: priority and P0 admission, children-first work, slots through review without step", read: candidateThirtyNineRule},
		{doc: "release 26.108.2: step slots, merged children no longer holding their parents, retro before merge", read: candidateHundredEightRule},
		{doc: "release 26.112.0: approval-bound past-review slots and the recorded run's own retro line", read: candidateHundredTwelveRule},
		{doc: "release 26.134.1: approval-bound slots, per-run retro line, running-check conflict deferral and retained Dispatch rank decisions", read: candidateHundredThirtyFourRule},
		{
			doc:  "the daemon's own rule, read from the value the daemon is built with (record.MainRule)",
			read: func() slotRule { return mainRuleFrom(record.MainRule) },
		},
	} {
		mustRegister(Admission, Rule[AdmissionRule]{
			Name:   each.read().name,
			Doc:    each.doc,
			Params: admissionParams(),
			New:    func(given Params) (AdmissionRule, error) { return each.read().with(given) },
		})
	}
}
