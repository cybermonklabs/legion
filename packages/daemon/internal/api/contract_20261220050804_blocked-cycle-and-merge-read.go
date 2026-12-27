package api

import (
	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261220050804 blocked-cycle-and-merge-read: the state names two waits it served under the words
// of other waits. Two surfaces of `GET
// /legion/v1/state` move, and no request shape moves.
// `admission.blocked` gained `cycle` on a row whose issue a Dispatch blocked_by link of its own held
// under an issue above it on its own parent chain that waited for it. The daemon no longer reads
// blocker keys (20261225061029 dispatch-eligibility-and-order), so it cannot see such a cycle, and
// no contract is served `cycle` any more: this entry's band, which took the key off for a caller
// below it, went with the key. The entry is released, so its record keeps the key path it added,
// and 20261225061029 records the removal.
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
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
				{Value: string(record.HeldRootMergeRead), Since: blockedCycleAndMergeReadContract},
			}},
		},
	})
}
