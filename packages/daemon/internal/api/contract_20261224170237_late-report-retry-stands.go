package api

// 20261224170237 late-report-retry-stands: `POST /legion/v1/handoff/complete` answers a retry of a
// completion the workflow took, sent after its attesting step started again, `409
// ATTESTATION_WAITING` ("this step started again after it took this completion; the completion its
// earlier run sent stands; this call recorded nothing"). A step starts again, raising its task's
// pass, after a late report whose returned inputs passed again, and after inputs a failed
// attestation waited on passed again.
//
// Below this entry the route read such a retry as a new completion: it compared the read head with
// the inputs' new passes and answered `409 ATTESTATION_OLD_HEAD` ("... nothing was recorded") where
// the head lacks one, `502 ATTESTATION_READ_FAILED` where the compare failed and `409
// ATTESTATION_INPUT_RUNNING` where an input had no usable pass, and otherwise handed it to the
// workflow core, which could take it again as the restarted run's report.
//
// The route knows the retry by its completion key: the same claim, phase, task, entry, commit,
// verdict, return and failed tasks as a completion whose key was applied at an earlier pass of the
// task, and which the workflow core did not refuse (a refusal the core spends marks its key too).
// It reads those keys only for an attesting step that waits for nothing and whose role's row holds
// a completion, and answers before it reads GitHub or records anything, so the key stays unspent.
// A completion at a new commit or with a new verdict carries a key of its own and keeps its path,
// as does every completion of a step that waits, of an implementation step and of a task with no
// attestations. The restarted run's report sent with the same commit and verdict as the taken one,
// from the entry the claim served before its new task is confirmed, is the one completion this
// answer cannot tell from a retry: once the claim confirms its new task, its entry and so its key
// differ.
//
// Why: #11265 made such a retry say that the earlier completion stands, so that it does not read
// as lost, and the join wait it relied on to know the retry is gone. The refusal code and the
// request and response shapes exist already.
const lateReportRetryStandsContract = 20261224170237

func init() {
	registerEntry(contractEntry{id: lateReportRetryStandsContract, slug: "late-report-retry-stands"})
}
