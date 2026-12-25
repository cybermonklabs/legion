package api

// 20261225061029 dispatch-eligibility-and-order: admission starts an issue by Dispatch's own
// eligibility (its unmet blockers) and orders the issues that have not started by Dispatch's
// committed delivery-rank order, so the daemon no longer reads blocker merges or asks for a rank
// decision. `GET /legion/v1/state` keeps the shape of `admission.rank`: `order` is the order the
// line takes, `setting` is `board_rank_alone`, and `readAt` and `unread` are null. The settings
// block no longer carries `blocker_merge_ends_wait`, which legion.yaml no longer sets; it was
// optional and absent while off, so a caller below this entry needs no stand-in. The entry ends
// the typing of `blocker_merge_ends_wait` below its own number (endedSettings).
const dispatchEligibilityAndOrderContract = 20261225061029

func init() {
	registerEntry(contractEntry{
		id: dispatchEligibilityAndOrderContract, slug: "dispatch-eligibility-and-order",
		endedSettings: []string{"blocker_merge_ends_wait"},
	})
}
