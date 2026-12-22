package api

// 20261220064903 join-waiting: `POST /legion/v1/handoff/complete` answers the workflow core's new
// refusal, `409 HANDOFF_JOIN_WAITING`, unspent, of a current completion of a task whose step waits
// for the join of its task's needs. Such a step has no run until the join ends, so the completion
// is of a run from before the join: a run a rejoin ended, or the run of a task that was stopped,
// removed by one version of the plan and given again by the next. Its words name the task and the
// issue and end "Nothing was recorded; end this turn without completing". The refusal moves
// nothing and counts no pass; the daemon writes no handoff record to Dispatch for such a
// completion, and applies no fact of GitHub for it while the wait holds. Each of those writes asks
// the workflow core's own condition of the completion (rule 9b's, on the completion's own task and
// entry) in its own transaction, under the fact lock, on the state the core then judges, so a join
// wait that begins or ends while the call is under way is seen by the write and the core alike. A
// pull request the route recorded from GitHub before the wait began stands, as GitHub's own
// delivery of it would: it is keyed by the read, not by the completion, whose key stays unspent.
// Where the condition holds before the route reads GitHub, the route reads nothing of GitHub; a
// refusal its read of GitHub would answer is given only where the condition still does not hold.
// Against the answers before this entry:
//   - At a step that attests nothing (a planner's), or on a plan that does not attest, such a
//     completion was taken: it moved the task out of its join wait before the join ended, with no
//     joined head, or the same completion's settle joined it again with its pass counted twice. It
//     is now refused, and nothing is recorded.
//   - At an attesting or an implementation step of a plan that attests, the route answered
//     `409 ATTESTATION_WAITING` for any completion while the task waited for its join. A current
//     one is now `HANDOFF_JOIN_WAITING`, and one of a step the task already left is judged as any
//     report of a step its task left (`409 HANDOFF_NOT_CURRENT_PHASE`, spent, or recorded where it
//     left its phase unreported). `ATTESTATION_WAITING` stays the answer for the other waits.
//   - The core reads the rule after its rule 9a (20261220024424): a completion of another place or
//     another run of a task that waits for its join is still `HANDOFF_NOT_CURRENT_STEP`.
//   - `POST /legion/v1/claims/owed` already tells a claim whose task waits for its join that it
//     owes nothing (a step that waits is not running), so no reminder asks for such a completion.
//
// No request or answer shape changes, and no value table widens.
const joinWaitingContract = 20261220064903

func init() {
	registerEntry(contractEntry{id: joinWaitingContract, slug: "join-waiting"})
}
