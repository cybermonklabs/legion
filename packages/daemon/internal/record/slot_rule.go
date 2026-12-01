package record

import (
	"cmp"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// SlotRule is one rule of which issues hold one of the cap's admission slots and how the waiting
// line gives the slots out: the phases that keep a slot, which waits on another issue give it
// back and after how long, whether such a wait stops the phase under way, the order of the line,
// what a start may take from the cap, what a head that conflicts with its base does, and where
// inside merging the slot goes back. It is a value with a name: the daemon runs its own rule
// (MainRule), and a test runs the daemon's own admission pass under another value it builds, so
// it shows that each reader takes its choice from the rule it was given.
//
// Every reader of the rule takes it from the pass, the engine or the projection it was given to
// (workflow.Config.SlotRule, which the admission pass reads through its engine, LineFacts.Rule):
// no reader reads a rule of its own choosing, and no rule is held in a package variable a reader
// could change, so two passes under two rules can run at once in one process.
type SlotRule struct {
	// Name is the rule's name, which a log line and a test's failure name it by. The zero value's
	// empty name is the daemon's own rule (OrMain).
	Name string
	// Commit is the commit of cybermonklabs/legion the rule's choices come from, so a reader can
	// read the code that made them.
	Commit string
	// KeepsSlotIn is every phase in which an issue the daemon has started can keep its slot
	// (SlotRule.PhaseKeepsSlot). A phase it leaves out holds none, and the start of that phase's
	// worker waits for no slot (workflow.StartOrOwe). KeepsSlotAt reads the issue as well.
	KeepsSlotIn []phase.Phase
	// BindsPastReview says whether an issue keeps a slot in accepting, retro and merging only
	// with a live binding of the effective review approval of its head (Issue.LiveSlotBinding).
	// The engine writes the binding at that approval under such a rule alone. A parent held
	// before its retro (HeldForChildren) keeps no slot, and no wait on another issue gives a
	// slot back in those three phases (blockers.waitsOf).
	BindsPastReview bool
	// LinkWaitGivesBack says whether a started issue that waits on an unfinished Dispatch
	// blocked_by link gives its slot back for the wait (blockers.waitsOf).
	LinkWaitGivesBack bool
	// ChildrenWaitGivesBack says whether a started parent that waits on its open Dispatch
	// children gives its slot back for the wait (blockers.waitsOf).
	ChildrenWaitGivesBack bool
	// WaitGrace is how long a wait on another issue that gives the slot back (LinkWaitGivesBack,
	// ChildrenWaitGivesBack) lasts before it does: a slot holder whose wait is younger than the
	// grace keeps its slot through it, as a holder keeps it through a wait the rule keeps the slot
	// for (blockers.KeptWaits), and the first admission pass at or after the wait's start plus the
	// grace gives the slot back as a rule with no grace gives it back at once (LineFacts.InWaitGrace,
	// blockers.waitsOf). The wait's start is the pass that first found the holder waiting while it
	// kept its slot, which marks it on the slot (Slot.WaitsSince). No pass is asked for at the
	// grace's end, since the daemon has no wake an admission pass can ask for at a moment of its
	// choosing: the slot goes back at the next pass after the grace, which every fact of the
	// project and every controller tick makes, and that delay is the rule's own (GraceOver). Zero,
	// the daemon's own, gives the slot back at the pass that finds the wait.
	WaitGrace time.Duration
	// WaitStopsPhase says whether an open Dispatch child of a started parent stops the phase under
	// way, cybermonklabs/legion#4592's wait (its spec, R9 to R13): under a rule where it
	// does, a parent whose phases have started and that stands in planning through accepting
	// (OpenChildHolds), its pull request not merged, moves into awaiting_children, a phase that
	// keeps no slot, in place of each start an open child holds and in the middle of a phase the
	// admission pass finds it in; its worker is told the phase ended and its task is retired; and
	// once no child of it is open the pass returns it to the start it held, or to the first step
	// after the implementer's for a held test, review or acceptance (ReturnStep). The started
	// parents are judged apart from the children-first wait of a first phase (StartedParents,
	// LineFacts.StartedParentWaits), the engine's guard on every phase start reads it
	// (workflow's childrenHoldingStart), and the admission pass moves and returns the parents
	// (admit's childrenWaits). A blocked_by link stops no phase under any rule. Under a rule where it
	// does not, as under the daemon's releases before #4592, an open child holds no start of a
	// started parent, whose phases go on as they did.
	WaitStopsPhase bool
	// OpenChildHoldsAcceptance says whether work under an issue beyond the issues beneath it in the
	// workflow holds the issue's acceptance — its sign-off, the close of a root, and the retro of a
	// parent no sign-off accepts (workflow's acceptanceHeld) — as cybermonklabs/legion#4592 brought
	// it (its spec's R8): a Dispatch child of the issue that is still open (ChildOpen,
	// SIGNOFF_CHILD_OPEN), and a root of any tree whose design-gate step rests on the issue's
	// approval while that root is still in the workflow (RestingRoots,
	// SIGNOFF_RESTING_ROOT_IN_WORKFLOW). An issue beneath it still in the workflow (OpenBeneath,
	// SIGNOFF_CHILD_IN_WORKFLOW) holds the acceptance under every rule. It is on in MainRule; under
	// a rule where it is off, the issues beneath it in the workflow alone hold the acceptance, as
	// under the daemon's releases before #4592.
	OpenChildHoldsAcceptance bool
	// Order is the order of the waiting line (Waiting), within each priority's band where the rule
	// bands the line (PriorityFirst).
	Order LineOrder
	// PriorityFirst says whether the waiting line is banded by priority before its order: each
	// entry stands in the band of the priority that places it (PriorityOf: the issue's own Dispatch
	// priority, else its tree root's), P0 first and an entry with neither after P3, and within one
	// band the line keeps Order (Waiting, cybermonklabs/legion#5365). The daemon's own rule bands
	// the line; the daemon's releases before the band did not.
	PriorityFirst bool
	// Take is what a start may take from the cap (admit's capLets).
	Take StartTake
	// Conflict is what a head that conflicts with its base does once a second read confirms the
	// conflict (workflow's mergeability, TableFor). Past the review it is also what the decision on
	// the conflict answers (classify.ConflictNeedsMergeUnder, ConflictWaitsForMerging), whom the
	// merge forward asks (MergeForwardAsker) and what a move past the review at a conflicting head
	// does (workflow's mergeForwardOnEntry).
	Conflict ConflictPath
	// ReleaseAtReady says whether an issue in merging gives its slot back at the merger's ready
	// mark: the merger's completion of merging, which records the head it stands on
	// (PhaseRow.HandoffCommit) while the issue waits in merging for the merge itself. It is read
	// only under a rule that keeps a slot in merging (KeepsSlotIn).
	ReleaseAtReady bool
	// StartsNow says whether an issue that admission reads as P0 (Issue.StartsNow) starts outside
	// the cap, R10 of the tool's spec, as the daemon starts one since cybermonklabs/legion#5488: the
	// cap counts only the holders below P0, so the pass that would start such an issue but for the
	// cap starts it, whatever the number of slots in use, while fewer P0 issues than the P0 bound in
	// force hold a slot, or always where none is in force; and every other hold on a start holds it
	// as before. Every reader reads it through StartsOutsideCap and CapCounted (p0_start.go). It is
	// on in MainRule; under a rule where it is off a P0 issue waits for a slot of the cap as any
	// issue does and the cap counts every holder, as the daemon admitted before R10.
	StartsNow bool
	// RetroAfterClose says whether the close of an issue whose newest run started and had no retro
	// opens that retro after the close, and whether a close keeps a retro under way for its agent,
	// as the daemon does since cybermonklabs/legion#5630 (workflow's retroAtClose): the close spares
	// the retro's agent, queues its start with no phase and its bound (RetroBound) 24 hours on, and
	// the linger's end leaves that issue's claims and workspace to the retro's end. It is on in
	// MainRule; under a rule where it is off, the close of an issue and its tree's linger close
	// every claim of it, as under the daemon's releases before #5630.
	RetroAfterClose bool
	// ConflictDefersForRound says whether a confirmed conflict in testing or reviewing, the
	// tester's and the reviewer's rounds, or held from either, leaves the round to go on at the
	// conflicting head, as the daemon does since cybermonklabs/legion#6233
	// (classify.ConflictDefersForRoundUnder): the decision on the conflict asks no merge there,
	// save in reviewing after a technical handoff at that head (classify.ConflictNeedsMergeUnder);
	// a move into either phase withdraws the implementer's open ask (workflow's mergeForwardOnEntry
	// and withdrawUnowed); and only an open ask of a merge forward at the head excuses a move from
	// the pair's count, its hooks and review_round_cap (workflow's excusedByConflict). It is on in
	// MainRule; under a rule where it is off, as under the daemon's releases before #6233, a
	// conflict in testing and reviewing is decided by the base's rules as in any phase before the
	// review, so the head moves back or the implementer is asked by the rule's conflict path
	// (Conflict), an ask of the implementer is kept into either phase, and a move at a head the
	// record holds conflicting is excused (classify.ConflictRound).
	ConflictDefersForRound bool
	// IdleReturn is how long a slot holder that waits on its children or on a person may go with
	// no turn of any of its roles before it gives its slot back (LineFacts.IdleReturns, admit's
	// releaseIdleSlots). Such a holder carries the mark of a release for a wait
	// (Issue.ReleasedForWaitAt), and the line keeps its place by that mark, ahead of every slot
	// given back after it, while it waits (Waiting). Zero, the daemon's own, gives no slot back for
	// idleness.
	IdleReturn time.Duration
	// Signals is the mode in which a pass under the rule admits below P0 by signals, as the
	// tool's spec R11 gives it (signals.Ceiling: the cap becomes a ceiling, and a start needs
	// each signal that has a limit under it; signals.Backoff: an allowance replaces the
	// ceiling), read through SignalsLet by admit's capLets. The pass reads the signals from the
	// snapshot its caller supplied (admit's UseSignals); with none, or one that is off, the
	// pass admits under the cap as the daemon's own rule does. signals.Off, the daemon's own, names
	// no mode, so the pass takes the snapshot's, which no caller supplies in the daemon until it is
	// turned on.
	Signals signals.Mode
}

// LineOrder is the order of the waiting line, a SlotRule's choice.
type LineOrder string

const (
	// LineReturnedOldestFirst is the daemon's own order: first the issues whose work came back,
	// oldest first, then the issues that have not started, by their tree root's Dispatch rank
	// (Waiting, WaitingLineBand).
	LineReturnedOldestFirst LineOrder = "returned_oldest_first"
	// LineReturnedByRank places an issue whose work came back by its board rank (RankLess over
	// its tree root's record and then its own) rather than by the moment its work came back.
	LineReturnedByRank LineOrder = "returned_by_rank"
	// LineBlockersFirst is the daemon's own order with the issues that a started issue waits on
	// placed first among the issues that have not started.
	LineBlockersFirst LineOrder = "blockers_first"
	// LineReturnedByFirstSlot places an issue whose work came back by the moment of its first slot
	// in its current generation (LineFacts.FirstSlots), the earliest first, rather than by the
	// moment its work came back: an issue the daemon started early that gave its slot back stands
	// ahead, when its work comes back, of the returned issues it started before.
	LineReturnedByFirstSlot LineOrder = "returned_by_first_slot"
	// LineReworkFirst is first in, first out for work already started: the issues whose work came
	// back go first, each by the moment of its first slot in its current generation
	// (LineFacts.FirstSlots), as LineReturnedByFirstSlot places them; then the issues of trees
	// already open that have not started themselves (LineFirstPhase), each tree by the moment its
	// root first took a slot in its current generation and each issue within a tree by its own
	// arrival in the line (LineFacts.Arrivals); and only then the trees not yet opened
	// (LineQueuedRoot), by the board's rank.
	LineReworkFirst LineOrder = "rework_first"
	// LineArrival is one queue in arrival order, with no part ahead of another and no rank: every
	// issue of the line, started or not, by the moment it arrived in the line in its current
	// generation (LineFacts.Arrivals), first in, first out.
	LineArrival LineOrder = "arrival"
)

// StartTake is what a start may take from the cap, a SlotRule's choice.
type StartTake string

const (
	// TakeOwnSlot is the daemon's own: a start that needs a slot takes one of its own, and only
	// while the cap has one free.
	TakeOwnSlot StartTake = "own_slot"
	// TakeCover lets an issue that a counted waiter waits on start on that waiter's slot whatever
	// the cap says, one such cover for each holder: the waiter gives its slot to the issue, which
	// holds it for the waiter until the issue is done or the waiter no longer waits on it, and the
	// waiter takes a slot of its own back at once then (LineFacts.Covers, admit's covers).
	TakeCover StartTake = "cover"
)

// ConflictPath is what a head that conflicts with its base does, a SlotRule's choice.
type ConflictPath string

const (
	// ConflictMergeForward is the daemon's own (cybermonklabs/legion#4979): the issue keeps its
	// phase and the base is merged forward (workflow's mergeForward). Before the review the
	// implementer is asked at once, save in testing and reviewing under a rule that defers a
	// conflict for the round (SlotRule.ConflictDefersForRound), where the round goes on at the
	// head. Past it, in merging the merger is asked, and in accepting or
	// retro, where the merge comes next before merging (classify.MergeComesNext), the head is
	// recorded conflicting, nobody is asked, and the issue's move into merging asks the merger.
	ConflictMergeForward ConflictPath = "merge_forward"
	// ConflictMovesBack moves the issue back to implementing by workflow.TriggerConflict, from
	// accepting, retro and merging as from testing and reviewing, where a rule that defers no
	// conflict for the round (SlotRule.ConflictDefersForRound off) decides it.
	ConflictMovesBack ConflictPath = "moves_back_conflict"
	// ConflictChecksRed moves the issue back to implementing by workflow.TriggerChecksRed, from
	// accepting, retro and merging as from testing and reviewing, where a rule that defers no
	// conflict for the round (SlotRule.ConflictDefersForRound off) decides it.
	ConflictChecksRed ConflictPath = "moves_back_checks_red"
	// ConflictImplementerMergesForward is cybermonklabs/legion#4464 without #4979, the path of
	// commit bafd3618: the issue keeps its phase in every phase, accepting, retro and merging
	// included, and the implementer is asked at once to merge the base forward there as well
	// (SlotRule.MergeForwardAsker). The merge forward past the review writes no supervise row and
	// takes no slot, as every merge forward does (workflow's mergeForward).
	ConflictImplementerMergesForward ConflictPath = "implementer_merges_forward"
)

// MainRule is the daemon's own rule, the one it is built with: a slot is kept from the start
// through the review and in held, except a parent held before its retro. In accepting, retro
// and merging, the issue keeps a slot only with a live approval binding. A parent in
// awaiting_children keeps none. A link wait or a children-first wait gives the slot back at the
// pass that finds it, with no grace, except in accepting, retro and merging; an open
// Dispatch child of a started parent stops the phase under way and moves the parent into
// awaiting_children, and holds its acceptance with a root resting on its approval
// (OpenChildHoldsAcceptance), both since cybermonklabs/legion#4592; the line stands by priority
// first (cybermonklabs/legion#5365) and, within one priority, work that came back goes first,
// oldest first, then the line by rank; a P0 issue starts outside the cap, under the P0 bound in
// force (StartsNow, R10, which cybermonklabs/legion#5488 brought), and every other start takes a
// slot of the cap; a conflicting head keeps its phase while the base is merged forward, in
// testing and reviewing leaves the round to go on at that head (ConflictDefersForRound, which
// cybermonklabs/legion#6233 brought), and past the review waits for merging, where the merger
// merges it (cybermonklabs/legion#4979); the close of an issue whose newest run started and had no
// retro opens that retro after the close (RetroAfterClose, which cybermonklabs/legion#5630
// brought); and no slot goes back because its holder is idle. Its commit is the commit the rule
// was first written as a value at.
var MainRule = SlotRule{
	Name:   "main",
	Commit: "0d3786da536722f2eb26a793ab1b9827b6e90f47",
	KeepsSlotIn: []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing, phase.Testing,
		phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging, phase.Held},
	BindsPastReview:          true,
	LinkWaitGivesBack:        true,
	ChildrenWaitGivesBack:    true,
	WaitGrace:                0,
	WaitStopsPhase:           true,
	OpenChildHoldsAcceptance: true,
	Order:                    LineReturnedOldestFirst,
	PriorityFirst:            true,
	Take:                     TakeOwnSlot,
	Conflict:                 ConflictMergeForward,
	ReleaseAtReady:           false,
	StartsNow:                true,
	RetroAfterClose:          true,
	ConflictDefersForRound:   true,
	IdleReturn:               0,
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
// design and a started child waits to be entered again; awaiting_person; the four phases a
// step's worker runs besides the owner's acceptance — planning, implementing, testing and
// reviewing; and held, which is reached here only where the record names no earlier phase for
// the hold (StandsAt). It also lists accepting, retro and merging, which require a live binding
// (KeepsSlotAt). Every other phase holds none, including done, which has finished, and
// awaiting_children, a parent waiting on its open children, which work under slots of their
// own (the spec of #4592, R11). A step after accepting whose phase keeps a slot waits for one
// (workflow.StartOrOwe).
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

// ReadsReadyMark says whether r reads the merger's ready mark (LineFacts.Ready): it gives a slot
// back there (ReleaseAtReady) and keeps one in merging, where the mark is made. The read of the
// line's facts reads the mark under such a rule alone (ReadLineFactsUnder).
func (r SlotRule) ReadsReadyMark() bool {
	r = r.OrMain()
	return r.ReleaseAtReady && r.PhaseKeepsSlot(phase.Merging)
}

// GraceOver says whether a wait on another issue that began at since has lasted r's grace by now
// (WaitGrace), so that it gives the slot back: at once under a rule with no grace, and from since
// plus the grace on under one with a grace. The pass that gives the slot back is the first at or
// after that moment, so the delay to it is the rule's own.
func (r SlotRule) GraceOver(since, now time.Time) bool {
	return !now.Before(since.Add(r.OrMain().WaitGrace))
}

// ConflictWaitsForMerging says whether, under r, a confirmed conflict where the merge comes next
// before merging, in retro or in accepting where no step of the task follows the acceptance
// (classify.MergeComesNext), records the head conflicting, asks nobody and waits for the issue's
// move into merging, where the merger is asked to merge the base forward: the daemon's own path
// (ConflictMergeForward, cybermonklabs/legion#4979), which a rule that names no path runs too.
// Under every other path a conflict in accepting, retro or merging is acted on at once: by the move
// back of a path that moves back (ConflictMovesBack, ConflictChecksRed), or by the implementer's
// merge forward (ConflictImplementerMergesForward). It is read by the decision on a confirmed
// conflict (classify.ConflictNeedsMergeUnder) and by a move past the review at a conflicting head
// (workflow's mergeForwardOnEntry).
func (r SlotRule) ConflictWaitsForMerging() bool {
	return r.conflictPath() == ConflictMergeForward
}

// MergeForwardAsker is the role r's conflict path asks to merge the base forward while the issue
// stands in at: the implementer in every phase under ConflictImplementerMergesForward, and under
// every other path the daemon's own answer (the package's MergeForwardAsker: the merger in merging,
// and the implementer before it). The engine's merge forward asks this role (workflow's
// mergeForward).
func (r SlotRule) MergeForwardAsker(at phase.Phase) claim.Role {
	if r.conflictPath() == ConflictImplementerMergesForward {
		return claim.RoleImplementer
	}
	return MergeForwardAsker(at)
}

// conflictPath is r's conflict path (Conflict), the daemon's own for a rule that names none.
func (r SlotRule) conflictPath() ConflictPath {
	return cmp.Or(r.OrMain().Conflict, ConflictMergeForward)
}

// pastReviewSlotPhases is the set of phases whose slots depend on an approval binding under
// a rule with BindsPastReview set.
var pastReviewSlotPhases = [...]phase.Phase{phase.Accepting, phase.Retro, phase.Merging}

// PastReviewSlotPhase reports whether at is one of the phases where a rule with BindsPastReview
// requires a live binding of the effective review approval.
func PastReviewSlotPhase(at phase.Phase) bool {
	return slices.Contains(pastReviewSlotPhases[:], at)
}

// KeepsSlotAt says whether an issue can keep its slot at at. Under a rule with BindsPastReview,
// accepting, retro and merging require a live binding, and a parent held before its retro keeps
// none while held. Every other rule reads the phase alone (PhaseKeepsSlot). Both a worker's
// start mark and KeepsSlot use this rule.
func (r SlotRule) KeepsSlotAt(issue Issue, at phase.Phase) bool {
	r = r.OrMain()
	if !r.PhaseKeepsSlot(at) {
		return false
	}
	if !r.BindsPastReview || !PastReviewSlotPhase(at) {
		return true
	}
	return issue.LiveSlotBinding() != nil && !(at == phase.Retro && HeldForChildren(issue))
}

// KeepsSlot is the phase half of r's admission rule, as the package's KeepsSlot is of the
// daemon's own: issue is in the workflow (InWorkflow) and stands, as StandsAt reads it, where
// r keeps a slot (KeepsSlotAt). A failed claim's hold stands at the phase it failed in.
func (r SlotRule) KeepsSlot(issue Issue) bool {
	return InWorkflow(issue) && r.KeepsSlotAt(issue, StandsAt(issue))
}

// NeedsSlot says whether issue must hold one of the cap's slots now under r, as the package's
// NeedsSlot says it under the daemon's own rule: its tree is live, its root does not linger, and
// it keeps a slot where it stands (KeepsSlot), including any required binding.
func (r SlotRule) NeedsSlot(issue, root Issue, live bool) bool {
	return live && !root.Lingers() && r.KeepsSlot(issue)
}

// InSlotlessPhase is r's phase half read the other way round over the working phases: issue
// stands, as StandsAt reads it, in a phase of phase.Order where KeepsSlotAt says no. Under
// MainRule this is accepting, retro and merging without a live binding, and a parent held before
// its retro; the package's InSlotlessPhase reads those three phases alone, with no binding, for
// the readers that mean the phases after the review whatever slot the issue holds. Under any
// rule, it names the working phases that rule leaves without a slot for this issue, whatever
// their place in the workflow.
//
// It is what the two readers of "holds no slot because its phase keeps none" ask: the repair of
// a worker with no task, whose own domain is the slot holders and which must reach such an issue
// besides (admit's readSlotHolders), and the state's answer of `why`, which serves such an issue
// at work no answer (projection's atWorkInSlotlessPhase). The readers that mean where the merge
// comes next on the task's own line, whatever slot the issue holds, read the workflow's walk and
// no phase of the rule: classify.MergeComesNext, and the decision on a conflict and the merge
// forward (classify.ConflictNeedsMergeUnder, workflow's merge forward), which read the rule's
// conflict path alone (Conflict).
func (r SlotRule) InSlotlessPhase(issue Issue) bool {
	at := StandsAt(issue)
	return slices.Contains(phase.Order, at) && !r.KeepsSlotAt(issue, at)
}

// ChildrenFirstCandidates is every issue of issues whose own first phase has not started yet and
// could, by key and sorted: it stands in the workflow, its tree is recorded, not lingering and
// under an open design gate, and it stands at phase.Admitted, its own first phase still to start.
// Those are the only issues whose first phase r's children-first rule can hold, so they are the
// only parents whose Dispatch children this judgement reads (readChildWaits). A parent whose
// phases started is read by StartedParents, since an open child holds every later phase start of
// it too under a rule whose wait stops the phase under way (WaitStopsPhase, the spec of #4592,
// R9). The keys come out sorted, so one pass reads the same set in the same order whatever order
// the records arrived in.
//
// The open gate is what puts the start of the wait where the spec puts it: at the gate's opening,
// before the architect's design-approved turn releases the wave. Before that opening a root's
// architect is still writing the spec and its own first phase is nothing the line would offer a
// slot to, so a root there waits for nothing and is told nothing; from the opening the root and
// every released member of its tree are issues whose first phase the line does offer a slot to,
// and each of them waits for whatever Dispatch still shows hanging under it.
//
// Under a rule whose start may take a cover (TakeCover) the gate's term is that it has opened at
// some time (TreeGate.EverOpened): a parent's wait on its children stands from the first opening
// of its design gate, also while a new spec version has closed the gate again, so a cover a child
// holds for its parent does not end with the version.
func (r SlotRule) ChildrenFirstCandidates(issues []Issue, gates map[string]TreeGate) []string {
	everOpened := r.OrMain().Take == TakeCover
	records := byKey(issues)
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		// The root must be among the records and must not linger. A root whose tree has left the
		// workflow is no part of a live read at all — its phase is done and its status is not
		// todo (Store.LiveIssues) — so an unrecorded root is a tree that has gone, and reading
		// the zero record's linger would answer false for exactly the case this test is for.
		root, recorded := records[issue.Tree]
		if issue.Phase != phase.Admitted || !InWorkflow(issue) || !recorded || root.Lingers() {
			continue
		}
		if gate := gates[issue.Tree]; !gate.Open() && !(everOpened && gate.EverOpened()) {
			continue
		}
		keys = append(keys, issue.Key)
	}
	slices.Sort(keys)
	return keys
}

// SignalsLet is what r decides for an entry below P0 that takes one of the cap's slots at a pass of
// kind, from the snapshot s the pass's caller supplied, the holders that the cap counts (capped,
// CapCounted) and the cap as a ceiling: signals.Decide in the rule's own mode, or in the snapshot's
// where the rule names none (Signals), so the daemon's own rule admits by signals once its caller
// supplies a snapshot that says so, and every other rule keeps the cap where its caller supplies
// none. It is a pure function of its arguments and decides nothing for an entry that starts outside
// the cap (StartsOutsideCap), which only the P0 bound decides.
func (r SlotRule) SignalsLet(kind signals.PassKind, s signals.Snapshot, capped, ceiling int) signals.Verdict {
	return signals.Decide(r.OrMain().Signals.Or(s.Mode), kind, s, capped, ceiling)
}

// KeepsOwnersDirection says whether r admits as the owner directed on 2026-11-24: R10 above P0
// (StartsNow), and below it the next issue in the line's priority order (PriorityFirst) while each
// signal of R11 is under its limit, with the cap as a ceiling only (Signals, in either of its
// modes). The daemon's own rule admits below P0 under the cap, so it does not.
func (r SlotRule) KeepsOwnersDirection() bool {
	r = r.OrMain()
	return r.StartsNow && r.PriorityFirst && r.Signals != signals.Off
}
