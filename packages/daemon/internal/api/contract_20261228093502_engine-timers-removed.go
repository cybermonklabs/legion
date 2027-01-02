package api

// 20261228093502 engine-timers-removed: The issue record and GET /legion/v1/state
// drop the optional architectStalls field. Why: the daemon no longer
// classifies architects as stalled on a clock.
const engineTimersRemovedContract = 20261228093502

func init() {
	registerEntry(contractEntry{id: engineTimersRemovedContract, slug: "engine-timers-removed"})
}
