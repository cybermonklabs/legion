package api

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261220050804 blocked-cycle-and-merge-read: the state names two waits it served under the words
// of other waits. Two surfaces of `GET
// /legion/v1/state` move, and no request shape moves.
// `admission.blocked` gains `cycle` on a row whose issue a Dispatch blocked_by link of its own holds
// under an issue above it on its own parent chain that waits for it, a parent's children-first wait
// or a started parent's wait on its open children (record.BlockedIssue.Cycle, from
// record.OpenChild.Cycle through record.ChildWaitRows): the key names that ancestor, and so names
// the row as a cycle, which neither wait ends by itself: only a person's act does. The
// row's `blockedBy` names the ancestor as before. Every other row carries no `cycle`. A caller
// below this entry is served `admission.blocked` without the key (withoutBlockedCycles, this
// entry's band), the shape its contract's record describes.
// `admission.held` serves `reason: root_merge_read` (record.HeldRootMergeRead) for issues
// whose root is waiting for a merge read before it can take a request for new work.
// Older callers that know `admission.held` see `tree_closed` with the same `heldBy`.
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
