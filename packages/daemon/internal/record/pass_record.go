package record

// The record of an admission pass that moves a slot: one structured log line per pass that gives
// out or takes back at least one slot (admit's promoteHolds, and admit's releaseTreeSlots for the
// slots a re-admitted root's tree gives back during a pause), written once the pass's fact
// commits, naming the slots in use after the pass, the cap, each slot given out, each slot taken
// back and each candidate of the line the pass passed over. The types below are the line's three
// lists, each element a JSON object whose fields are named issue, kind, reason and place.

// SlotGiven is one slot a pass gave out: the issue and the kind of entry it stood as
// (LineKind.String()), or GivenApprovalRestore when an approval owed the slot.
type SlotGiven struct {
	Issue string `json:"issue"`
	Kind  string `json:"kind"`
}

// GivenApprovalRestore is the grant of a slot an effective review approval owed.
const GivenApprovalRestore = "approval_restore"

// SlotTaken is one slot a pass took back: the issue that held it and the path of the pass that
// took it.
type SlotTaken struct {
	Issue  string          `json:"issue"`
	Reason SlotTakenReason `json:"reason"`
}

// SlotPassed is one candidate of the line the promotion passed over: its issue, the kind of entry
// it stood as (LineKind.String()), its place in the line the pass read, counted from 1, and why
// the promotion went past it.
type SlotPassed struct {
	Issue  string           `json:"issue"`
	Kind   string           `json:"kind"`
	Place  int              `json:"place"`
	Reason SlotPassedReason `json:"reason"`
}

// SlotTakenReason is the path of a pass that took a slot back, the word SlotTaken carries.
type SlotTakenReason string

const (
	// TakenPastReview is the release of an issue whose phase keeps no slot, awaiting_children
	// aside: its work stands past its review (NeedsSlot, admit's releaseSlots).
	TakenPastReview SlotTakenReason = "past_review"
	// TakenLinkWait is the release for a wait of a started issue that waits on an unfinished
	// Dispatch blocked_by link (admit's releaseSlotsForWaits).
	TakenLinkWait SlotTakenReason = "link_wait"
	// TakenChildrenWait is the release of a started parent that waits on its open Dispatch
	// children: the release for that wait (admit's releaseSlotsForWaits), or the release of a
	// parent that stands in awaiting_children, which keeps no slot (NeedsSlot, admit's
	// releaseSlots).
	TakenChildrenWait SlotTakenReason = "children_wait"
	// TakenDeclaredWait is the release for a wait of a started issue whose worker declared a wait
	// that stands on its run, and that waits on no issue besides (admit's releaseSlotsForWaits).
	TakenDeclaredWait SlotTakenReason = "declared_wait"
	// TakenOutOfWork is the release of an issue out of the workflow: done, a Dispatch status the
	// workflow does not run, or a tree that no longer runs (NeedsSlot, admit's releaseSlots).
	TakenOutOfWork SlotTakenReason = "out_of_work"
	// TakenTreeLingers is the release of an issue whose tree's root lingers after its close
	// (NeedsSlot, admit's releaseSlots).
	TakenTreeLingers SlotTakenReason = "tree_lingers"
	// TakenRootReadmitted is the release of every slot of a tree whose own root is admitted again
	// while its project is paused, so that the tree does not come back holding the slots of its
	// generation before (admit's releaseTreeSlots).
	TakenRootReadmitted SlotTakenReason = "root_readmitted"
)

// SlotPassedReason is why the promotion passed over a candidate, the word SlotPassed carries.
type SlotPassedReason string

const (
	// PassedCap is a candidate that needs a slot while the cap has none free (admit's capLets).
	PassedCap SlotPassedReason = "cap"
	// PassedWaits is a candidate that waits on another issue (blockers.LineWaitsOn).
	PassedWaits SlotPassedReason = "waits"
	// PassedDeclaredWait is a candidate whose worker's declared wait still stands
	// (LineEntry.WaitingOn).
	PassedDeclaredWait SlotPassedReason = "declared_wait"
	// PassedHeldKey is the candidate a hold stopped the pass at: one the Dispatch consumer has
	// still to catch up on, or one the boot's catch-up still holds.
	PassedHeldKey SlotPassedReason = "held_key"
	// PassedTreeCleanup is a queued root whose tree's cleanup is reserved and has still to confirm
	// before the tree can open its next epoch (treelifecycle.ErrCleanupReserved): a workflow tree's,
	// or that of a tree the operator opened, once its close has reserved the cleanup; before that
	// close the pass records PassedOperatorTree.
	PassedTreeCleanup SlotPassedReason = "tree_cleanup"
	// PassedOperatorTree is a queued root whose tree the operator holds: an operator spawn opened
	// that tree under the root's key, and no close has reserved its cleanup yet
	// (treelifecycle.ErrAuthorityHeld). The root waits for the operator's close of that tree and
	// its confirmation, not for a slot or for a workflow tree's cleanup. Once the operator's close
	// has reserved the cleanup, the pass meets treelifecycle.ErrCleanupReserved and records
	// PassedTreeCleanup, though OperatorHoldsTree still answers true until the cleanup confirms.
	PassedOperatorTree SlotPassedReason = "operator_tree"
	// PassedNotResumable is an answered root that may not resume in its own session
	// (workflow.Unresumable).
	PassedNotResumable SlotPassedReason = "not_resumable"
	// PassedSignal is a candidate below P0 that a signal with a limit holds: admission by signals
	// (SlotRule.SignalsLet) lets no start through while a signal binds (admit's capLets).
	PassedSignal SlotPassedReason = "signal"
	// PassedTick is a candidate below P0 that a tick's pass leaves for an event's or a signal's
	// deadline: admission by signals starts nothing below P0 at the tick (SlotRule.SignalsLet).
	PassedTick SlotPassedReason = "tick"
	// PassedP0Bound is a P0 candidate that starts outside the cap and that the P0 bound holds,
	// because the P0 holders have reached it (admit's capHold, P0BoundRefusalLine).
	PassedP0Bound  SlotPassedReason = "p0_bound"
	PassedFlow     SlotPassedReason = "flow"
	PassedFlowTick SlotPassedReason = "flow_tick"
)
