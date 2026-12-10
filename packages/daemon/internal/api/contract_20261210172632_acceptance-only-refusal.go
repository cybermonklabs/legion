package api

// 20261210172632 acceptance-only-refusal: register_plan refuses one more plan, in the 409
// PLAN_REFUSED answer it already gives, with one reason in its existing reasons list: a task whose
// only step is acceptance:owner and that needs other tasks. The reason names the task and says
// that this release of Legion does not carry it out yet. Such a task has no step before its
// acceptance, so the owner's sign-off has no step to accept, and the owner's sign-off on the heads
// of the tasks it needs comes in a later release. The same reason replaces the reason of a task
// with no implementer for such a task that needs no other task, which was already refused. The
// route refuses a first plan before the fact, and the workflow refuses a later version under the
// fact lock, in the same shape. No request or response field, error code, table or value set
// changes, so clients that read PLAN_REFUSED and its reasons also read this refusal.
const acceptanceOnlyRefusalContract = 20261210172632

func init() {
	registerEntry(contractEntry{id: acceptanceOnlyRefusalContract, slug: "acceptance-only-refusal"})
}
