package api

// 20261129202346 status-writes-name-their-reading: the routes that write an issue's status in
// Dispatch for a caller (set_status, release_children, rerun_child) write it at the Dispatch
// sequence of the reading it was decided on, and refuse an issue of another Dispatch project.
// IssueStatusRequest gains expectedSequence, required: the last_seq of the caller's reading of the
// issue. set_status refuses a request with no expectedSequence, or one below 1, as a blank field,
// with the 400 MISSING_FIELD `expectedSequence is required`, first among its refusals; then the
// grant's refusals, CONTROLLER_REQUIRED, the project step, and only then INVALID_STATUS. The
// project step of all three routes refuses a key that is no issue key with the 400 INVALID_ISSUE
// (new on set_status) and an issue of another Dispatch project with the new 403
// ISSUE_OF_ANOTHER_PROJECT, which names both projects, before any Dispatch read or write and any
// record write; a release that names one such child refuses the whole wave. Each status write is
// fenced (Dispatch's expected_sequence): set_status at expectedSequence, release_children at its
// own reading of each child, and rerun_child at its own reading of the child, which it now reads
// in the request and refuses with the 409 ISSUE_CHANGED, naming both statuses, where Dispatch
// shows another status than the record took. Dispatch's ISSUE_CHANGED, a change recorded after
// the reading, is answered with the 409 ISSUE_CHANGED on all three routes, where it was a 502:
// the caller reads the issue again rather than sending the same request again. On
// release_children it names the child that changed and the children the request wrote before it,
// which stand. A reading at no sequence reaching the write is refused with the new 500
// STATUS_WRITE_UNFENCED, and nothing is written. DISPATCH_FAILED and Dispatch's other refusals
// name their cause: `Dispatch status write of <KEY> to <status> failed: <the error>`, and
// `Dispatch refused the status write of <KEY> to <status>: <Dispatch's message>` under
// Dispatch's code. Each write leaves one log line naming its caller, and each failed write one
// naming its cause. A person's move between the caller's reading and the write was written over
// before, and nothing told who asked for a write or why one failed. An earlier daemon refuses the
// new member and an earlier plugin sends none, so the boot and image gates require a paired
// daemon, plugin and worker image. This change adds no answer key or enumeration value: no
// shaping band changes, and every previous contract's answer and request record stays intact.
const statusWritesNameTheirReadingContract = 20261129202346

func init() {
	registerEntry(contractEntry{id: statusWritesNameTheirReadingContract, slug: "status-writes-name-their-reading"})
}
