package api

// 20261225061029 dispatch-eligibility-and-order: admission starts an issue by Dispatch's own
// eligibility (its unmet blockers) and orders the issues that have not started by Dispatch's
// committed delivery-rank order, so the daemon no longer reads blocker merges or asks for a rank
// decision. In `GET /legion/v1/state`, `admission.rank` keeps `setting` (`board_rank_alone`) and
// `order` (the order the line takes), and gains `revision`: the revision of Dispatch's committed
// order the daemon last took (`dispatch_issues.order_revision`, record.Store.RankOrderRevision),
// absent before the daemon has taken an order. `readAt` and `unread`, the status of the decision
// read this release ends, are no longer sent; a caller below this entry is served them null, as
// an earlier daemon served them before its first read (withRetiredRankRead), and is served the
// state without `revision` (withoutRankRevision, this entry's band). The settings block no longer
// carries `blocker_merge_ends_wait`, which legion.yaml no longer sets; it was optional and absent
// while off, so a caller below this entry needs no stand-in. The entry ends the typing of
// `blocker_merge_ends_wait` below its own number (endedSettings).
const dispatchEligibilityAndOrderContract = 20261225061029

func init() {
	registerEntry(contractEntry{
		id: dispatchEligibilityAndOrderContract, slug: "dispatch-eligibility-and-order",
		bands: []stateNarrowing{
			{contract: dispatchEligibilityAndOrderContract, state: withoutRankRevision, dropped: "admission.rank.revision"},
		},
		standIns:      []standIn{{contract: dispatchEligibilityAndOrderContract, state: withRetiredRankRead}},
		endedSettings: []string{"blocker_merge_ends_wait"},
	})
}
