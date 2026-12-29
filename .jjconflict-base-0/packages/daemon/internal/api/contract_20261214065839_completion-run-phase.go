package api

// 20261214065839 completion-run-phase: `completionPhase`, which the completion-phase entry
// (contract_20261207105549_completion-phase.go) adds to
// `GET /legion/v1/issues/{key}/record?claim=<token>`, is the phase of the stored run the claim
// runs, or last ran, at the issue's generation
// (record.Store.RunOfClaim, record.Run.Phase: the phase of that run's stored place and role), and
// no longer the phase the claim's role works where its task stands. A plan of several tasks runs
// steps of two tasks at one time, so the issue's phase, and a role's phase in it, no longer name
// the step a claim completes. An architect claim that runs no such run, as at admitted, reads the
// phase its task stands in. Any other claim that runs no such run, and a claim whose completion is
// of no task of the plan, reads no completionPhase: no phase is guessed from the role, the task or
// the issue. completionStanding scopes a plan to the task of that run, else to the task that
// merges, and an issue with no plan keeps the issue's standing. The run is read in the record's
// repeatable-read snapshot beside the claim, the issue, its phases rows, its plan and
// NewestRetroAfterClose, and the completion route selects from the same reads in its own snapshot
// (selectCompletion). completionRetroReport does not change.
//
// No key, value, route or request moves, so the entry holds no band, no value strip and no row: a
// caller below it is served the same keys and values. No plugin before this entry reads either
// key; the `legion` tool's handoff_complete reads both (packages/pi-shared/src/legion-phase-ops.ts,
// packages/pi-shared/src/handoff-record.ts).
const completionRunPhaseContract = 20261214065839

func init() {
	registerEntry(contractEntry{id: completionRunPhaseContract, slug: "completion-run-phase"})
}
