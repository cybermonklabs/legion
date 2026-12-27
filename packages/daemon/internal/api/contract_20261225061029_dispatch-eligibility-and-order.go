package api

// 20261225061029 dispatch-eligibility-and-order: admission starts an issue by Dispatch's own
// eligibility and orders the issues that have not started by Dispatch's committed delivery-rank
// order, so the daemon no longer reads blocker merges or asks for a rank decision. The daemon keeps,
// per issue, only Dispatch's `eligible` answer (`dispatch_issues.eligible`, null until Dispatch has
// reported it, which holds the issue), read from each issue payload and each
// `issue.eligibility_changed` event; it reads no blocker keys and ignores `unmet_blockers`.
// In `GET /legion/v1/state`, `admission.rank` keeps `setting` (`board_rank_alone`) and `order`
// (the order the line takes), and gains `revision`: the revision of Dispatch's committed order the
// daemon last took (`dispatch_issues.order_revision`, record.Store.RankOrderRevision), absent before
// the daemon has taken an order. `readAt` and `unread`, the status of the decision read this release
// ends, are served at no contract any more: a retired field is not served empty, and every
// reader's schema takes both as optional, so a caller below this entry reads the rank without them,
// as the frozen-contract rule in contract_shapes_test.go allows; it is served the state without
// `revision` (withoutRankRevision, this entry's band). `admission.blocked.*.blockedBy` names open
// children only: a row of an issue that waits on blockers Dispatch reports unfinished carries no
// `blockedBy`, which is optional at every contract, and its `admission.held.*` row of reason
// `dispatch_blocker` carries no `heldBy`, optional at every contract too. `admission.blocked.*.cycle` is served at no
// contract any more, since the daemon cannot see a child blocked by its own ancestor without the
// blocker keys; it was optional, so a caller below this entry reads the row without it, as it read
// every row that named no cycle. Released entry 20261220050804 still records its addition, and this
// entry records its removal, under the frozen-contract rule.
// `issues.*.waitingLine.priority` is served at no contract any more: the line is ordered by
// Dispatch's committed order, in which an issue's priority has no part, so the daemon has no value
// to put there. It was optional and absent under board rank alone, the only setting this release
// serves, so a caller below this entry reads the member without it, as it read every member of a
// board-rank line. A reader takes the line's order from `place` and `length`, and the whole order
// from `admission.rank.order`. The wave release answer lists a held child, one Dispatch reports not
// eligible, with no `blockedBy`, and its `started` names each child the release started. The
// settings block no longer carries `blocker_merge_ends_wait`, which legion.yaml no longer sets; it
// was optional and absent while off, so a caller below this entry needs no stand-in. The entry ends
// the typing of `blocker_merge_ends_wait` below its own number (endedSettings).
const dispatchEligibilityAndOrderContract = 20261225061029

func init() {
	registerEntry(contractEntry{
		id: dispatchEligibilityAndOrderContract, slug: "dispatch-eligibility-and-order",
		bands: []stateNarrowing{
			{contract: dispatchEligibilityAndOrderContract, state: withoutRankRevision, dropped: "admission.rank.revision"},
		},
		endedSettings: []string{"blocker_merge_ends_wait"},
	})
}
