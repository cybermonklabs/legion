package api

// 20261212165454 stamped-plan-and-gate-reads: register_plan reconstructs held task text whose
// rendering grammar is unknown from the exact held plan document and version before recording
// the comparison fact. Reconstruction stays bound to the exact stored text and version and
// applies only to the plan actually compared.
// A failed prerequisite held-plan read returns the existing RECORD_UNAVAILABLE; a failed held
// document read returns the existing plan-document refusal. Neither records a new plan.
// The existing running-task read happens after recording: its failure still returns
// RECORD_UNAVAILABLE with the plan already taken.
//
// Gate requirements and ancestor-view reads parse each selected stored version using the renderer
// stamp fetched beside its Markdown. Omitted and null stamps select the base grammar.
//
// This changes interpretation and pre-recording behavior only. No request or response members or
// served-table rows change.
const stampedPlanAndGateReadsContract = 20261212165454

func init() {
	registerEntry(contractEntry{id: stampedPlanAndGateReadsContract, slug: "stamped-plan-and-gate-reads"})
}
