package api

// 20261210172632 acceptance-only-refusal: register_plan takes a task whose only step is
// acceptance:owner when it needs other tasks. The owner signs off the task's own pull request
// head, the join of the heads its needed tasks passed at. That acceptance forwards no earlier
// report and records no per-task verdict. A task with that one step and no needs remains refused
// in the existing 409 PLAN_REFUSED answer, with one reason naming the task and saying this release
// does not carry it out yet. That reason replaces the no-implementer reason. The route refuses
// a first plan before the fact, and the workflow refuses a later version under the fact lock,
// in the same shape. No request or response field, error code, table or value set changes.
const acceptanceOnlyRefusalContract = 20261210172632

func init() {
	registerEntry(contractEntry{id: acceptanceOnlyRefusalContract, slug: "acceptance-only-refusal"})
}
