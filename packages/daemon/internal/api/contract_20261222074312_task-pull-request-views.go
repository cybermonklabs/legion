package api

// 20261222074312 task-pull-request-views: `GET /legion/v1/state` and
// `GET /legion/v1/issues/{key}/record` keep `pullRequest` as an issue summary. When several tasks
// merge, it represents the newest recorded merge of their own pull requests, ordered by merge time
// then by pull request number. Before any such merge, it still represents the newest open pull
// request in the set. An issue with neither serves none. The selection for an issue with at most
// one merging task is unchanged. A reader that knows its task uses `tasks[].pullRequest`, not the
// issue summary.
//
// Each `pullRequests[].reviewDecision` reads the review round for that pull request's task. A
// linked pull request that is not the task's own still reads the decision recorded on the pull
// request itself. A task done at its merge can serve `tasks[].claim` for that merger's late
// handoff if the claim has no open run and last ran that merge. No field or value table changes.
const taskPullRequestViewsContract = 20261222074312

func init() {
	registerEntry(contractEntry{id: taskPullRequestViewsContract, slug: "task-pull-request-views"})
}
