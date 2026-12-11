package api

// 20261210033803 plan-attestation-refusals: register_plan refuses more plans, in the 409
// PLAN_REFUSED answer it already gives, one reason for each cause in its existing reasons list.
// It refuses an implementation task that no testing or review step attests; a step that attests
// a task while it names the key of one of that task's implementation steps; a step that attests a
// task that merges by itself while its own task needs, directly or through other tasks, a task
// whose start waits for that merge; a step that a later version adds and that attests a done
// task; a plan whose waits form a cycle; and an `attests` word that names a task its task does not
// reach through its needs. The route itself refuses no new cause before the fact; the
// workflow judges these under the fact lock, against the steps the version stores, and its
// refusal reaches the caller in the same shape. An issue whose persisted experiment group is the
// owner doing the whole issue alone is outside the first four. register_plan of the version in
// force again is answered as its first registration was, so a registration repeated is taken; a
// later version that changes only the text of running tasks is taken and keeps their stored steps
// and types. No request or response field, error code, table or value set changes, so clients
// that read PLAN_REFUSED and its reasons also read these refusals.
const planAttestationRefusalsContract = 20261210033803

func init() {
	registerEntry(contractEntry{id: planAttestationRefusalsContract, slug: "plan-attestation-refusals"})
}
