package api

// 20261227223255 stopped-issue-refusals: a stop a person or the project's controller made holds an
// issue until a move of that issue's own status, so two calls that would run a stopped issue again
// refuse, and the tree's close waits for each child Dispatch still shows open.
// `POST /legion/v1/issues/status` answers `409 ROOT_STOPPED` when the project's controller asks
// for `todo` on a tree root the daemon records as stopped: only the root's own person, or the
// daemon's `todo` for a person's approval of its primary spec, runs a stopped root again. Nothing
// is written to Dispatch. A controller's `todo` of a stopped member that is no root is not refused.
// `POST /legion/v1/children/rerun` answers `409 CHILD_STOPPED`, after `CHILD_RUNNING`, when the
// child the managing architect names is stopped: the architect cannot undo that stop, and nothing
// is written.
// `POST /legion/v1/roots/close` refuses a close a child holds in this order. First it answers
// `SIGNOFF_CHILD_IN_WORKFLOW` while a child in the root's own tree is still in the workflow
// (`record.OpenBeneath`), whatever Dispatch shows of it. Then it answers `SIGNOFF_CHILD_OPEN`
// while any child of the root that Dispatch shows at a status but done is open
// (`record.ChildOpenForClose`): a stopped child, a child in icebox and a child still verifying
// hold the close too. Last, where Dispatch itself refuses the root's `done` for a child of another
// project that it shows open, the daemon relays that refusal as `409 SIGNOFF_CHILD_OPEN`, which
// names each such child and asks for it to be done, icebox no longer enough. Dispatch has no
// cancelled status: a cancel is done with its reason.
// `POST /legion/v1/signoff` is unchanged: it keeps `record.ChildOpen`, and a child of another
// project done or in icebox does not hold it. The refusals' shape is the one every refusal has.
const stoppedIssueRefusalsContract = 20261227223255

func init() {
	registerEntry(contractEntry{id: stoppedIssueRefusalsContract, slug: "stopped-issue-refusals"})
}
