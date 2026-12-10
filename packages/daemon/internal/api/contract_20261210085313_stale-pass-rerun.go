package api

// 20261210085313 stale-pass-rerun: on a run that selects task attestation, a testing or review step
// whose pass a later commit of its task's work made stale runs again, in the session of the agent
// that gave the pass, once the task's last step passed and before the task merges, is done or
// starts the tasks that need it: a pass of the task's own work, and a pass a step of a task that
// implements none gave its inputs, which its later steps' commits change; a commit of another step,
// a join and a merge of the base each make such a pass stale. The rerun's start names the head the
// pass read and the head the task's work stands at, and the pass of a step before the last takes the
// task back to its last step, whose pass stands. Such a run only reads what changed and pushes no
// commit: `POST /legion/v1/handoff/complete` of it that fails nothing and names a head other than
// the one the task's work stands at is refused `409 RERUN_COMMIT_PUSHED`, recording nothing and
// leaving the completion unspent, so the same report applies at that head. A merge forward of that
// head that lands while the run goes on moves it to the head the merge left, where the run's report
// is taken, and its report at the head the merge replaced is refused as before,
// `409 HANDOFF_HEAD_MERGED_FORWARD`. A report of such a run that fails returns the task as any failure
// does. A stale step whose role the deployment no longer defines starts no role: its task stops,
// naming the step, as a move into such a step stops it. No request or response field, table or
// value set changes, and every client that reads a refusal's code reads this one.
const stalePassRerunContract = 20261210085313

func init() {
	registerEntry(contractEntry{id: stalePassRerunContract, slug: "stale-pass-rerun"})
}
