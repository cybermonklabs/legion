package api

// 20261211234112 merge-rerun: on a run that selects task attestation, a new head of the own pull
// request of a task that stands at its merge runs each step of the task whose pass the new head
// made stale again at that head, beside the merge, in the session of the agent whose pass went
// stale, while the task stays at its merge and the issue in merging; the merger keeps its run and
// is held until each such step passed again at that head. `POST /legion/v1/handoff/complete` of
// such a run is judged where the run stands: at its step, in the phase of that step's role, so the
// route's entry, row and worker fences are the step's and not the merge's; a claim of the same role
// whose run of the step ended stands in merging as before. The merger's completion of merging while
// the hold stands at the head its open pull request stands at is refused `409 MERGE_RERUN_HELD`,
// recording nothing and leaving the completion unspent, so the same completion applies once the
// daemon tells the merger that it may merge. A late report of a run again beside the merge that a
// newer head of the task's work or the merge of its pull request ended is refused
// `409 RERUN_ENDED`, also where the entry fence would refuse it, since the next run of its step,
// which a newer head starts at once, raised a later entry; the handoff record it names counts as
// used, as at every `409 RERUN_ENDED`. `POST /legion/v1/claims/owed` answers that the role of such a
// run owes the phase of its step while the run is open, and that a merger the hold holds owes no
// completion, as a merger a merge forward holds owes none. No request or response field, table or
// value set changes, and every client that reads a refusal's code and message reads these.
const mergeRerunContract = 20261211234112

func init() {
	registerEntry(contractEntry{id: mergeRerunContract, slug: "merge-rerun"})
}
