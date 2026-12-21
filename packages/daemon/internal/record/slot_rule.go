package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// SlotRule is one rule of which issues hold one of the ceiling's admission slots and how the
// waiting line gives the slots out: the phases that keep a slot, whether a wait on a blocked_by
// link gives it back, the order of the line, and the mode a pass admits new runs by signals in. It
// is a value with a name: the daemon runs its own rule (MainRule), and a test runs the daemon's
// own admission pass under another value it builds, so it shows that each reader takes its choice
// from the rule it was given.
//
// The rule decides only the rows and the new runs. Whether a run continues is its permit
// (RunPermit, Continues), which no rule changes: a run that continues takes its row back in the
// pass its wait ends, whatever the count, and never reaches the ceiling or the signals
// (admit's capHold).
//
// Every reader of the rule inside the admission pass, the engine and the projection takes it from
// the pass, the engine or the projection it was given to (workflow.Config.SlotRule, which the
// admission pass reads through its engine, LineFacts.Rule), and no rule is held in a package
// variable a reader could change, so two passes under two rules can run at once in one process.
// Two readers outside them read MainRule, the daemon's own rule: blockers.WaitedOn, the
// controller tick's choice of what it reads again, and the API's restartedIssue (KeepsSlot).
type SlotRule struct {
	// Name is the rule's name, which a test's failure names it by. The zero value's empty name is
	// the daemon's own rule (OrMain).
	Name string
	// KeepsSlotIn is every phase in which an issue the daemon has started can keep its slot
	// (SlotRule.PhaseKeepsSlot). A phase it leaves out holds none, and the start of that phase's
	// worker waits for no slot (workflow.StartOrOwe). KeepsSlotAt reads the issue as well.
	KeepsSlotIn []phase.Phase
	// LinkWaitGivesBack says whether a started issue that waits on an unfinished Dispatch
	// blocked_by link gives its slot back for the wait (blockers.waitsOf). A started parent that
	// waits on its open Dispatch children, and a started issue whose worker's declared wait stands,
	// give their slots back for the wait under every rule.
	// Accepting, retro and merging give no row back for a wait on another issue under any rule
	// (PastReviewSlotPhase).
	LinkWaitGivesBack bool
	// Order is the order of the waiting line (Waiting) within each band of Dispatch's decision.
	Order LineOrder
	// Signals is the mode in which a pass under the rule admits new runs by signals
	// (signals.Ceiling: the cap becomes a ceiling, and a new run needs each signal that has a
	// limit under it), read through SignalsLet by admit's capHold. The pass reads the signals from
	// the snapshot its caller supplied (admit's UseSignals); with none, or one that is off, the
	// pass admits new runs below the ceiling as the daemon's own rule does. signals.Off, the
	// daemon's own, names no mode, so the pass takes the snapshot's, which no caller supplies in
	// the daemon until it is turned on.
	Signals signals.Mode
}

// LineOrder is the order of the waiting line, a SlotRule's choice.
type LineOrder string

const (
	// LineReturnedOldestFirst puts returned work first within each band, oldest first.
	// New starts follow in Dispatch's decision order.
	LineReturnedOldestFirst LineOrder = "returned_oldest_first"
	// LineReturnedByRank places an issue whose work came back by its board rank (RankLess over
	// its tree root's record and then its own) rather than by the moment its work came back.
	LineReturnedByRank LineOrder = "returned_by_rank"
)

// MainRule is the daemon's own rule, the one it is built with: a slot is kept in every phase a
// started run has runnable work in — admitted while its architect writes the design, the worker
// phases, step, accepting, retro, merging, and held — except a parent held before its retro; a
// run waiting on a person, the root's wait for its design's approval among them, keeps none; a
// parent in awaiting_children keeps none; a link wait gives the slot back at the pass that finds
// it, except in accepting, retro and merging; the line follows Dispatch's decision, with returned
// work first and oldest first within each band; and new runs start by signals only once the
// pass's caller supplies a snapshot that names a mode (Signals). No priority level changes any of
// it.
var MainRule = SlotRule{
	Name: "main",
	KeepsSlotIn: []phase.Phase{phase.Admitted, phase.Planning, phase.Implementing, phase.Testing,
		phase.Reviewing, phase.Step, phase.Accepting, phase.Retro, phase.Merging, phase.Held},
	LinkWaitGivesBack: true,
	Order:             LineReturnedOldestFirst,
}

// OrMain is r, or MainRule where r is the zero value a caller that names no rule holds: a
// workflow.Config, a LineFacts or an admission built without one runs the daemon's own rule.
func (r SlotRule) OrMain() SlotRule {
	if r.Name == "" {
		return MainRule
	}
	return r
}

// PhaseKeepsSlot says whether r lists at as a phase that can keep its slot (KeepsSlotIn).
// MainRule's list, the daemon's own, starts with admitted, where a root's architect writes its
// design and a started child waits to be entered again; the phases a step's worker runs besides
// the owner's acceptance — planning, implementing, testing, reviewing, and step, where a role of
// the deployment or of the issue's plan works; accepting, retro and merging; and held, which is
// reached here only where the record names no earlier phase for the hold (StandsAt): a hold an
// earlier release left with no phase, whose origin the step-run upgrade keeps unknown
// (PlanTask.HoldOriginUnknown), never read as admitted. Every other phase holds none, including
// awaiting_person, where a run waits on a person (the root's wait for its design's approval among
// them) and reserves nothing; verifying, where a merged issue's close waits for its checks and for
// the issues beneath it; done, which has finished; and awaiting_children, a parent waiting on its
// open children, which work under slots of their own.
//
// It is written as one list, in the rule value, so that a later change adds or removes one entry
// and every reader of the rule moves with it. Two read it through KeepsSlotAt, and a difference
// between them would be a deadlock: the cap's own half (KeepsSlot) and the mark a start of a
// phase worker carries for the slot it waits for (workflow.StartOrOwe), whose row the outbox
// holds unclaimable while the issue holds no slot. InSlotlessPhase is the complement of
// KeepsSlotAt over the working phases, for the repair that must reach an issue holding no row.
func (r SlotRule) PhaseKeepsSlot(at phase.Phase) bool {
	return slices.Contains(r.OrMain().KeepsSlotIn, at)
}

// pastReviewSlotPhases is the set of phases past a run's review: its acceptance, its retro and
// its merge.
var pastReviewSlotPhases = [...]phase.Phase{phase.Accepting, phase.Retro, phase.Merging}

// PastReviewSlotPhase reports whether at is one of the phases past a run's review: accepting,
// retro and merging. A run there gives no row back for a wait on another issue
// (blockers.waitsOf), since its work there writes no more of the change, and a parent held before
// its retro stands at retro holding none (KeepsSlotAt).
func PastReviewSlotPhase(at phase.Phase) bool {
	return slices.Contains(pastReviewSlotPhases[:], at)
}

// KeepsSlotAt says whether an issue can keep its slot at at: r lists the phase (PhaseKeepsSlot),
// and the issue is no parent held before its retro, which waits on its open children and keeps
// none while held (HeldForChildren, read at retro by StandsAt). Both a worker's start mark and
// KeepsSlot use this rule.
func (r SlotRule) KeepsSlotAt(issue Issue, at phase.Phase) bool {
	return r.PhaseKeepsSlot(at) && !(at == phase.Retro && HeldForChildren(issue))
}

// KeepsSlot is the phase half of r's admission rule, as the package's KeepsSlot is of the
// daemon's own: issue is in the workflow (InWorkflow) and stands, as StandsAt reads it, where
// r keeps a slot (KeepsSlotAt). A failed claim's hold stands at the phase it failed in.
func (r SlotRule) KeepsSlot(issue Issue) bool {
	return InWorkflow(issue) && r.KeepsSlotAt(issue, StandsAt(issue))
}

// NeedsSlot says whether issue must hold one of the cap's slots now under r, as the package's
// NeedsSlot says it under the daemon's own rule: its tree is live, its root does not linger, and
// it keeps a slot where it stands (KeepsSlot).
func (r SlotRule) NeedsSlot(issue, root Issue, live bool) bool {
	return live && !root.Lingers() && r.KeepsSlot(issue)
}

// InSlotlessPhase is r's phase half read the other way round over the working phases: issue
// stands, as StandsAt reads it, in a phase of phase.Order where KeepsSlotAt says no. Under
// MainRule this is a parent held before its retro. Under any rule, it names the working phases
// that rule leaves without a slot for this issue, whatever their place in the workflow.
//
// It is what the two readers of "holds no slot because its phase keeps none" ask: the repair of
// a worker with no task, whose own domain is the slot holders and which must reach such an issue
// besides (admit's readSlotHolders), and the state's answer of `why`, which serves such an issue
// at work no answer (projection's atWorkInSlotlessPhase). The readers that mean where the merge
// comes next on the task's own line, whatever slot the issue holds, read the workflow's walk and
// no phase of the rule: classify.MergeComesNext, and the decision on a conflict and the merge
// forward (classify.ConflictNeedsMerge, workflow's merge forward).
func (r SlotRule) InSlotlessPhase(issue Issue) bool {
	at := StandsAt(issue)
	return slices.Contains(phase.Order, at) && !r.KeepsSlotAt(issue, at)
}

// SlotHolders is a project's holders of an admission slot as the ceiling counts them
// (HoldersOf): Count is every slot row of the project, each holder counted once whatever its
// phase or priority level. No holder is counted apart.
type SlotHolders struct {
	Count int
}

// HoldersOf counts the slots of slots whose issue is one of issues: issues is one project's
// records and slots may be every project's, so a slot of an issue not among issues is counted
// nowhere. Every reader of the ceiling counts through it — the promotion, its free-slot reading
// and the stall measure — so all of them count the same rows of one record.
func HoldersOf(issues []Issue, slots []Slot) SlotHolders {
	known := make(map[string]struct{}, len(issues))
	for i := range issues {
		known[issues[i].Key] = struct{}{}
	}
	var held SlotHolders
	for _, slot := range slots {
		if _, ok := known[slot.Issue]; ok {
			held.Count++
		}
	}
	return held
}

// CapCounted is the active count the ceiling reads under r, of held (HoldersOf): every slot row
// of the project, with no split by priority level. A row stands only for a permitted run with
// runnable work, since every wait gives its row back (KeepsSlotIn, blockers.waitsOf) and a
// continuing run takes it back in the pass its wait ends, so the count is the project's runnable
// runs.
func (r SlotRule) CapCounted(held SlotHolders) int {
	return held.Count
}

// SignalsLet is what r decides for a new run's first admission at a pass of kind, from
// the snapshot s the pass's caller supplied, the active count (capped, CapCounted) and the cap as a
// ceiling: signals.Decide in the rule's own mode, or in the snapshot's where the rule names none
// (Signals), so the daemon's own rule admits by signals once its caller supplies a snapshot that
// says so, and every other rule keeps the ceiling where its caller supplies none. It is a pure
// function of its arguments. The admission pass offers it new runs alone: a run that continues
// (Continues) never reaches it, and no priority level is asked.
func (r SlotRule) SignalsLet(kind signals.PassKind, s signals.Snapshot, capped, ceiling int) signals.Verdict {
	return signals.Decide(r.OrMain().Signals.Or(s.Mode), kind, s, capped, ceiling)
}
