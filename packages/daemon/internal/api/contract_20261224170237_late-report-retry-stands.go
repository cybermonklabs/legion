package api

// 20261224170237 late-report-retry-stands: `POST /legion/v1/handoff/complete` answers a resend of
// a completion the workflow took, sent from the same served entry after its attesting step started
// again, `409 ATTESTATION_WAITING` ("this step started again after it took this completion; the
// completion its earlier run sent stands; this call recorded nothing"). A restart raises the
// task's pass and keeps the role's row completed, so the resend's own key is new.
//
// Below this entry the route read such a resend as a new completion: it compared the read head
// with the inputs' passes and answered `409 ATTESTATION_OLD_HEAD` ("... nothing was recorded")
// where the head lacks one, `502 ATTESTATION_READ_FAILED` where the compare failed and `409
// ATTESTATION_INPUT_RUNNING` where an input had no usable pass; otherwise the workflow core judged
// it, and refused a report of an entry behind a run the restart moved back `409
// HANDOFF_STALE_ENTRY`.
//
// The route knows the resend by its completion key: the same claim, phase, task, entry, commit,
// verdict, return and failed tasks as a completion whose key was applied at an earlier pass of the
// task and which the workflow core did not refuse (a refusal the core spends marks its key too).
// It reads those keys only for an attesting step that waits for nothing and whose role's row holds
// a completion, and answers before it reads GitHub or records anything, so the key stays unspent.
// A completion at a new commit, with a new verdict, return or failed tasks, or from another served
// entry carries a key of its own and keeps its path, as does every completion of a step that
// waits, of an implementation step and of a task with no attestations. The route cannot tell a
// resend from the restarted run's own report with the same commit, verdict, return and failed
// tasks sent from the same served entry; that report gets this answer too. The core refused such
// a report of an entry behind the restarted run below this entry, so no report it would have taken
// is lost: the claim's answer changes, and the core no longer queues the current entry to the
// claim again for that call.
//
// Why: #11265 made such a resend say that the earlier completion stands, so that it does not read
// as lost, and the join wait it relied on to know the resend is gone. The refusal code and the
// request and response shapes exist already.
const lateReportRetryStandsContract = 20261224170237

func init() {
	registerEntry(contractEntry{id: lateReportRetryStandsContract, slug: "late-report-retry-stands"})
}
