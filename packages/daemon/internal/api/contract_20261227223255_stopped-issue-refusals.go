package api

// 20261227223255 stopped-issue-refusals: a stop a person or the project's controller made holds an
// issue until a move of that issue's own status, so two calls that would run a stopped issue again
// refuse.
// `POST /legion/v1/issues/status` answers `409 ROOT_STOPPED` when the project's controller asks
// for `todo` on a tree root the daemon records as stopped: only the root's own person, or the
// daemon's `todo` for a person's approval of its primary spec, runs a stopped root again. Nothing
// is written to Dispatch. A controller's `todo` of a stopped member that is no root is not refused.
// `POST /legion/v1/children/rerun` answers `409 CHILD_STOPPED`, after `CHILD_RUNNING`, when the
// child the managing architect names is stopped: the architect cannot undo that stop, and nothing
// is written.
// The refusals' shape is the one every refusal has. close_root makes no refusal of this entry: it
// queues Dispatch's verified close (20261225061236), and Dispatch refuses that close while a child
// is at a status but done.
const stoppedIssueRefusalsContract = 20261227223255

func init() {
	registerEntry(contractEntry{id: stoppedIssueRefusalsContract, slug: "stopped-issue-refusals"})
}
