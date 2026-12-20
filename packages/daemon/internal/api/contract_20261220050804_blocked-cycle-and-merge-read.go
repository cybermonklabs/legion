package api

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261220050804 blocked-cycle-and-merge-read: dispatch://INFRA-6532, t-queued-root -- the state
// names two waits it served under the words of other waits. Two surfaces of `GET
// /legion/v1/state` move, and no request shape moves.
// `admission.blocked` gains `cycle` on a row whose issue a Dispatch blocked_by link of its own holds
// under an issue above it on its own parent chain that waits for it, a parent's children-first wait
// or a started parent's wait on its open children (record.BlockedIssue.Cycle, from
// record.OpenChild.Cycle through record.ChildWaitRows): the key names that ancestor, and so names
// the row as a cycle, which neither wait ends and only a person's removal of the link moves. The
// row's `blockedBy` names the ancestor as before. Every other row carries no `cycle`. A caller
// below this entry is served `admission.blocked` without the key (withoutBlockedCycles, this
// entry's band), the shape its contract's record describes.
// `admission.held` serves `reason: root_merge_read` (record.HeldRootMergeRead), which
// `LEGION_HELD_REASONS` names from this entry on, for an issue of a tree whose root's request for
// new work waits for the daemon's read of its earlier merge (record.Issue.MergeReadWaits), held by
// that root: such an issue read `tree_closed` while its root's linger deadline was still ahead and
// `design_gate` once it had passed, neither of which names the read. A caller below this entry
// knows no such word, so the daemon serves the row's `reason` as `tree_closed`, with its `heldBy`,
// the root (shaping.go's heldReasonStandIn), the one of the two that is true in both windows: a
// value strip that reads the word's arrival from answers.go's EnumeratedFields, to which this
// entry adds it, and follows the contract the caller states, else its pod's lowest:
// `withoutUnadmittedHeldWords`, 219's frozen row of shaping.go's `valueStrips`, so this entry adds
// no strip of its own. `tree_closed` arrived with the field at heldContract, so every reader that
// knows `admission.held` admits it.
// The change ships no store migration. The tick controller notice carries the same rows
// (record.Notice.Blocked and Held) in its raw payload, which the notice read-back serves as it was
// queued (AnswerControllerNotice, an identity answer). The release before decodes a queued notice
// strictly and knows no `cycle`, so a rollback takes the key off each queued notice of its project
// first (store's blocked_cycle_way_back.sql; docs/rollbacks/sections/
// rolling-back-the-release-that-names-a-blocked-by-cycle.md).
const blockedCycleAndMergeReadContract = 20261220050804

func init() {
	registerEntry(contractEntry{
		id: blockedCycleAndMergeReadContract, slug: "blocked-cycle-and-merge-read",
		bands: []stateNarrowing{
			{contract: blockedCycleAndMergeReadContract, state: withoutBlockedCycles, dropped: "admission.blocked's cycle"},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
				{Value: string(record.HeldRootMergeRead), Since: blockedCycleAndMergeReadContract},
			}},
		},
	})
}

// withoutBlockedCycles is state whose `admission.blocked` names no `cycle`, the one key
// blockedCycleAndMergeReadContract added to a row. A state whose rows name none is returned as it
// is, with no copy made; otherwise the rows are copied before the key is cleared, so the state the
// source answered is left as it was for the next caller.
func withoutBlockedCycles(state State) (State, bool) {
	if !slices.ContainsFunc(state.Admission.Blocked, func(row BlockedIssue) bool { return row.Cycle != "" }) {
		return state, false
	}
	blocked := make([]BlockedIssue, len(state.Admission.Blocked))
	for i, row := range state.Admission.Blocked {
		row.Cycle = ""
		blocked[i] = row
	}
	state.Admission.Blocked = blocked
	return state, true
}
