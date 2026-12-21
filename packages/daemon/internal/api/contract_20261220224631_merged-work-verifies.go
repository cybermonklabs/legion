package api

// 20261220224631 merged-work-verifies: `POST /legion/v1/tasks/stop` refuses the owner's stop of a
// task while a task of the issue verifies, `409 MERGED_WORK_VERIFIES`, and writes nothing: no task
// of the issue runs while its merged work verifies, and a stop taken then held the issue in a phase
// in which its close and its next change never ran. The words say that a later version of the plan
// that adds a task opens the issue's next change, and that one that removes the task drops it only
// while it waits or is stopped. No request or answer shape changes, and no value table widens.
const mergedWorkVerifiesContract = 20261220224631

func init() {
	registerEntry(contractEntry{id: mergedWorkVerifiesContract, slug: "merged-work-verifies"})
}
