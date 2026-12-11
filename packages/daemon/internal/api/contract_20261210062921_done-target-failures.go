package api

// 20261210062921 done-target-failures: a step that attests tasks no longer returns a task that is
// done. `POST /legion/v1/handoff/complete` of a testing or review step whose failedTasks, or whose
// one failed input, names a done task leaves that task done with the verdicts it was done with:
// the completion writes no evidence of it, and Legion records the failure as a reported defect of
// the issue (kind defect, the reporting role, and the head the step read: its completion's commit,
// or the head of the review whose rejection records it), whose text names the task, the reading
// task, step, role, run entry and join attempt, and the report. One reading run makes one defect of
// each done task, whatever replay or second report of that read comes. A report that fails done
// tasks alone counts as a pass of its step, a review's as its approval would, though no review
// approved it; the step's row keeps the report's own verdict and the review's decision, no return
// or review round is counted, and the next step's start says why the step passed. A report that
// fails tasks that are not done as well returns those alone, as before. A review's request for
// changes of a step that reads one done task passes the step once the reviewer completed its read;
// before, the completion reports it. The completion route can now answer two refusals of
// report_defect's, each recording nothing and leaving the completion unspent, so the same
// completion applies once its cause is gone:
// `409 DEFECT_HEAD_REQUIRED` where the commit the report read, which the defect records, is no
// full commit id of 40 lowercase hex, as report_defect takes a head; and
// `409 DEFECT_LIMIT_REACHED`, report_defect's bound and sentence, where recording the defects
// would pass the twenty open reported defects an issue holds, until a withdrawal makes room.
// report_defect's callers, phases and bounds do not change. No request or response field, table or
// value set changes, and every client that reads a refusal's code reads these.
const doneTargetFailuresContract = 20261210062921

func init() {
	registerEntry(contractEntry{id: doneTargetFailuresContract, slug: "done-target-failures"})
}
