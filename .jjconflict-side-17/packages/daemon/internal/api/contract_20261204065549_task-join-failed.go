package api

// 20261204065549 task-join-failed: the daemon tells the issue's architect, in the notice kind
// `task-join-failed`, that a task whose step waits for the join of its needs cannot end that join,
// because GitHub has no branch of a need: the reason names the task, the need and its branch, and
// the notice is told at the first try of the row that makes the join that GitHub answers with no
// such branch, and again only after a try that failed for another cause (the daemon's taskBranch,
// joinCannotEnd, taskJoinToldPrefix). The kind rides inside the payload of a notice row
// (`record.validNoticeKinds`), as the kinds of entries before this one do, and is no key or value
// of an answer a plugin parses:
// `GET /legion/v1/state` and every other answer keep their shapes, so this entry holds no band, no
// value strip and no row. An outbox payload is decoded strictly, so no daemon of an earlier release
// decodes such a row, and one row fails every read of the issue's role runs; the way back of this
// change's migration (`store/migrations/20261204062900_join_wait.up.sql`) deletes those rows
// before a rollback.
const taskJoinFailedContract = 20261204065549

func init() {
	registerEntry(contractEntry{id: taskJoinFailedContract, slug: "task-join-failed"})
}
