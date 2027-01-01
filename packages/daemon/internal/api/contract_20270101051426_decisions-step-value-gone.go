package api

// 20270101051426 decisions-step-value-gone: `decisions` leaves the recorded values of
// `gatedSteps[].step` (designSteps in answers.go), on `GET /legion/v1/state` and on `GET
// /legion/v1/issues/{key}/record`. No daemon that holds the entry 20261202213731 decisions-step-gone
// sends the value, and each daemon that may still run holds it. The rows of the step leave the
// daemon's store in the same change (migration 20270101112417), so this daemon reads none that it
// could send. The contract's schema (`legionGatedStepView` in `packages/contracts/src/legion-api.ts`)
// narrows with the table to the names of `DESIGN_GATE_STEPS`.
//
// A value that a contract admits otherwise stays admitted, because a plugin can read a daemon older
// than itself. This one leaves because no such daemon sends it. A plugin of an older contract reads
// every answer as before: it parses the value, and never met it from this daemon. No route, request
// field, answer key or sent value moves.
const decisionsStepValueGoneContract = 20270101051426

func init() {
	registerEntry(contractEntry{id: decisionsStepValueGoneContract, slug: "decisions-step-value-gone"})
}
