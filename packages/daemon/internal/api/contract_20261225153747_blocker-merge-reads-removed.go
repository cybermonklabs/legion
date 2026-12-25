package api

// 20261225153747 blocker-merge-reads-removed: the daemon reads no blocker's pull requests from
// GitHub, so no confirmed merge ends a `blocked_by` wait, which lasts until the blocker is `done`,
// and the state's `settings` no longer carry `blocker_merge_ends_wait`, which legion.yaml no longer
// sets: the daemon accepts the key there with one warning that it changes nothing. A caller below
// this entry is served no stand-in: the key was optional and absent while the switch was off, which
// is what such a caller now reads. The entry ends the typing of `blocker_merge_ends_wait` below its
// own number (endedSettings), which its fixture records as
// `{"key": "blocker_merge_ends_wait", "until": true}` on the state's row.
//
// blockerMergeReadsRemovedContract is this entry's id.
const blockerMergeReadsRemovedContract = 20261225153747

func init() {
	registerEntry(contractEntry{
		id: blockerMergeReadsRemovedContract, slug: "blocker-merge-reads-removed",
		endedSettings: []string{"blocker_merge_ends_wait"},
	})
}
