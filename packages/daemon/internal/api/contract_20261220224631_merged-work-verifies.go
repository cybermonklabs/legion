package api

// 20261220224631 merged-work-verifies: `POST /legion/v1/tasks/stop` refuses the owner's stop of a
// task while a task of the issue verifies, `409 MERGED_WORK_VERIFIES`, and writes nothing: no task
// of the issue runs while its merged work verifies, and a stop taken then held the issue in a phase
// in which its close and its next change never ran. The words say that a later version of the plan
// that adds a task opens the issue's next change. The state's `waitsFor.task` of a task that waits
// for a verifying, and the words of its `409 ATTESTATION_WAITING`, name the task the issue's
// verifying stands over, also once a version makes a task it adds the plan's sink (entry
// 20261220042206 said the task that merges). No request or answer shape changes, and no value
// table widens.
const mergedWorkVerifiesContract = 20261220224631

func init() {
	registerEntry(contractEntry{id: mergedWorkVerifiesContract, slug: "merged-work-verifies"})
}
