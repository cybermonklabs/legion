package api

// 20261219051005 run-superseded: a step whose role or model is gone fails to start, and the step
// waits for the deployment or a plan version to define its role again.
// `POST /legion/v1/handoff/complete` answers the workflow core's new refusal of a completion read
// against a run that such a start supersedes. That start is owed to the run's task at its place,
// above the run's entry, and the record holds no run of it. The refusal is `409
// HANDOFF_RUN_SUPERSEDED`, unspent, and changes nothing. Its words name both entries and tell the
// worker to end its turn and tell the architect. A task that moves off a place, by a move on, a
// return or an input's return, leaves no start owed there: the core moots it as no longer wanted.
// A task whose owed start has no run (refused, or held while its agent is busy) makes no role
// current, so a completion of another task that only that task made current is refused
// `HANDOFF_NOT_CURRENT_PHASE` as before. No request or answer shape changes, and no value table
// widens.
const runSupersededContract = 20261219051005

func init() {
	registerEntry(contractEntry{id: runSupersededContract, slug: "run-superseded"})
}
