package api

// 20261231063439 stale-plugin-owed-work: a process on another plugin contract is relaunched onto
// this daemon's plugin only when its claim owes a task the process has not taken, so a new
// release alone restarts no agent. `api.State.claimsToRefresh` counts only such claims, and a
// controller in a turn keeps that turn until it ends, as every other role does.
const stalePluginOwedWorkContract = 20261231063439

func init() {
	registerEntry(contractEntry{id: stalePluginOwedWorkContract, slug: "stale-plugin-owed-work"})
}
