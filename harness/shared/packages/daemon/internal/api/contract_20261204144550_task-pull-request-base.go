package api

// 20261204144550 task-pull-request-base: the daemon refuses an implementer's completion of
// implementing `409 HANDOFF_PULL_REQUEST_BASE` when the open pull request on its task's branch is
// against another branch than the task's base, for a task whose base is a need's branch or its
// join branch (record.StoredPlan.BaseOf: a task that needs others, implements and does not merge;
// the join branch is its own branch and `.join`). The refusal names the pull request, its base,
// the task's base and `gh pr edit <n> --base <base>`, and records nothing, as
// `HANDOFF_NO_PULL_REQUEST` records nothing: the work of such a task joins into the task that needs
// it through its base, and its review reads its pull request. The one task of a plan, a task that
// needs none, the task that merges and an issue with no plan rows read no base, so a stacked
// change still opens its pull request against another issue's branch. No request or answer shape
// changes, and the code rides the refusal body every refusal of the route has, so this entry
// holds no band, no value strip and no row; a plugin of an earlier contract shows the code and
// its text as it shows any refusal of the daemon.
const taskPullRequestBaseContract = 20261204144550

func init() {
	registerEntry(contractEntry{id: taskPullRequestBaseContract, slug: "task-pull-request-base"})
}
