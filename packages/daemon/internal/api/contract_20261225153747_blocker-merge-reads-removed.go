package api

// 20261225153747 blocker-merge-reads-removed: the daemon reads no blocker's pull requests from
// GitHub, so no confirmed merge ends a `blocked_by` wait, which lasts until the blocker is `done`,
// and the state's `settings` no longer carry `blocker_merge_ends_wait`, which legion.yaml no longer
// sets: the daemon accepts the key there with one warning that it changes nothing. A caller below
// this entry is served the stand-in `blocker_merge_ends_wait: true`, the value the switch carried
// where a project had turned it on (withBlockerMergeEndsWait), which no reader acts on. The entry
// ends the typing of `blocker_merge_ends_wait` below its own number (endedSettings), which its
// fixture records as `{"key": "blocker_merge_ends_wait", "until": true}` on the state's row.
//
// blockerMergeReadsRemovedContract is this entry's id.
const blockerMergeReadsRemovedContract = 20261225153747

func init() {
	registerEntry(contractEntry{
		id: blockerMergeReadsRemovedContract, slug: "blocker-merge-reads-removed",
		standIns:      []standIn{{contract: blockerMergeReadsRemovedContract, state: withBlockerMergeEndsWait}},
		endedSettings: []string{"blocker_merge_ends_wait"},
	})
}

const blockerMergeEndsWaitStandIn = true

func withBlockerMergeEndsWait(state State) State {
	state.Settings.blockerMergeEndsWaitShown = true
	return state
}
