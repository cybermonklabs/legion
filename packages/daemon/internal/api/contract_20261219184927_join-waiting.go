package api

// 20261219184927 join-waiting: a completion the workflow judges current, of a task whose step waits
// for the join of its task's needs, is refused `409 HANDOFF_JOIN_WAITING`, unspent, and changes
// nothing (intake.JoinWaiting). Such a step has no run of the current join: every run the record
// holds at it is from before the join, a run a rejoin ended or the run of a task that was stopped,
// removed by one version of the plan and given again by the next. The completion route reads the
// claim's open run, else its latest run at the issue's generation, so a worker's completion of such
// a run reached the workflow and, at a step that attests nothing or on a plan that does not attest,
// moved the task out of its join wait before the join ended. The workflow is the one judge, under
// the fact's lock: the route refuses no join wait itself and writes nothing for it before the
// workflow answers. A completion at an attesting or an implementation step of a plan that attests,
// which the route answered `409 ATTESTATION_WAITING` while its step waited for its join, now
// reaches the workflow: a current one is answered `409 HANDOFF_JOIN_WAITING`, and one of a step the
// task left is judged as any such report (`409 HANDOFF_NOT_CURRENT_PHASE`, spent, or recorded where
// it left its phase unreported). `ATTESTATION_WAITING` stays the answer for the other waits. The
// words name the task and the issue and end "Nothing was recorded; end this turn without
// completing". LEGION ruled so at 2026-12-19 18:27:35Z (INFRA-6532). No request or answer shape
// changes, and no value table widens: the refusal's code is a value no reader enumerates.
const joinWaitingContract = 20261219184927

func init() {
	registerEntry(contractEntry{id: joinWaitingContract, slug: "join-waiting"})
}
