package api

// 20261212165454 stamped-plan-and-gate-reads: register_plan reconstructs held task text whose
// rendering grammar is unknown from the exact held plan document and version before recording
// the comparison fact. Reconstruction stays bound to the exact stored text and version and
// applies only to the plan actually compared.
// A failed prerequisite held-plan read returns the existing RECORD_UNAVAILABLE; a failed held
// document read returns the existing plan-document refusal. Neither records a new plan.
// The existing running-task read happens after recording: its failure still returns
// RECORD_UNAVAILABLE with the plan already taken.
// Where the plan in force is one only earlier owners gave, which the workflow passes over, and the
// version given is a later version of its document, register_plan reads that plan's version and
// its held task text on a best-effort basis. Where that read works, the version read is held for
// the fact, and the give compares tasks only where the tree stops passing the plan over before the
// fact. Where the plan document read, its parse or a held task text's read fails, the fact holds no
// version and the give is taken rather than answered the plan-document refusal; a tree that stops
// passing the plan over before the fact then refuses the give as a changed plan in force, as
// before.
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
