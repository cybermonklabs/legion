package api

// 20261204221307 pull-requests: dispatch://INFRA-5910 -- the pull requests of an issue are a set,
// each pull request on the branch of its plan's task, the task's own and each other on that branch,
// and each pull request the issue links, in any repository (D2), and the state shows each of them.
// `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record` gain `pullRequests` on each
// issue (api.Issue.PullRequests, api.SetPullRequestView): each pull request of the set
// (record.Store.PullRequestSetsOf), in the order of their repositories, compared without case, and
// numbers, absent where the set holds none. Each is the view every pull request of the state is,
// with two keys more: `task`, the task whose branch it is on in the issue's repository, absent for
// a pull request the issue links that is on no task's branch and for each pull request of an issue
// with no plan rows, and `linked`, whether the issue links it in Dispatch. `reviewDecision` of each
// is its own: for the issue's own pull request, the own pull request of the task that merges, the
// reviewer's; for a pull request the issue links that is not the issue's own, the one it holds
// itself (record.PullRequest.ReviewDecision); and none for another pull request on the task's
// branch that the issue does not link, which no round reviews. `pullRequest` keeps its key, and
// for every caller it is the task's own pull request, the issue's merge, open or merged, with the
// decision of its own round, and where the issue has none, the newest open pull request of the
// set, the one GitHub changed last (record.PullRequest.ChangedAfter: the later HeadUpdatedAt, a
// pull request with none the oldest), then the higher number. So a caller below this entry reads,
// as the issue's one pull request, the task's own (D8). `mergeWait` describes the review round of
// the newest open pull request of the set, else of the merge. `repo` of a
// pull request is its own repository, which for a pull request the issue links can be any
// repository. A pull request a correction of the issue's repository left open on the repository
// the issue left is in neither the set nor the merge, so no view serves it, and the issue's next
// task names it (dispatch://INFRA-5910/comment/234a0d3e-de71-4456-bafe-c042a6191e4d).
//
// Both routes' `closeWait` (api.CloseWaitView) gains `pullRequests` (api.CloseWaitPullRequestView):
// each pull request of the issue's set that holds its close (workflow's setHolds, D4), with `repo`
// and `number` as the issue's link names them, `hold`, why it holds the close (`open`, `unread`,
// `unserved` or `unreadable`), and `since`. A pull request linked while the issue waits in
// verifying holds its close there as it held the move into verifying, and close-wait.md names the
// same items. As every member of `closeWait`, the words of `hold` are not enumerated: no plugin
// code reads them.
//
// A caller below this entry, by the contract it states, else its pod's highest, is served each
// issue without `pullRequests` and its `closeWait` without `pullRequests` (this entry's band,
// withoutPullRequests): its strict reader refuses a key it does not name, and `pullRequest` is all
// it reads of an issue's pull requests. The band takes no key another band takes, though the
// verifying entry's band takes the whole `closeWait` that holds one of them for a caller below both
// (shaping.go's stateNarrowings).
//
// `pullRequests.*.state` and `pullRequests.*.mergeState` are enumerated rows of this entry
// (enumeratedFields), with the words of `pullRequest`'s own two fields (answers.go's
// pullRequestStateWords and mergeStateWords), each recorded whole at it, since the key arrived with
// the entry. `packages/contracts/src/legion-api.ts` mirrors `pullRequests` and
// `closeWait.pullRequests`. No request a plugin sends moves.
//
// The record of the set is migration `20261204192929_pull_requests_by_repository_and_number`,
// which keys `pull_requests` by repository and number and keeps an issue's links to pull requests
// in `pull_request_links`; it moves the daemon's own record and is no part of this number.
//
// pullRequestsContract is this entry's id. The band names the entry by this constant, and code
// that compares a contract with it reads entryNumber(pullRequestsContract), the number this build
// gives the entry.
const pullRequestsContract = 20261204221307

func init() {
	registerEntry(contractEntry{
		id: pullRequestsContract, slug: "pull-requests",
		bands: []stateNarrowing{
			{contract: pullRequestsContract, issue: withoutPullRequests, dropped: "the issues' pullRequests and closeWait.pullRequests"},
		},
		enumeratedFields: []EnumeratedField{
			// `state` and `mergeState` of each pull request of an issue's set
			// (api.SetPullRequestView; record.PullRequestState and GitHub's own merge state for the
			// head, as `pullRequest` carries them). Both arrived with `pullRequests`, so no value of
			// either is served down.
			{Answer: AnswerState, KeyPath: issueKeyPath + "pullRequests.*.state", Values: setPullRequestStates()},
			{Answer: AnswerState, KeyPath: issueKeyPath + "pullRequests.*.mergeState", Values: setMergeStates()},
		},
	})
}

// setPullRequestStates and setMergeStates are the words of `pullRequest`'s `state` and
// `mergeState` (answers.go's pullRequestStateWords and mergeStateWords) at this entry, which
// `pullRequests` arrived at: no pull request of the set is served below it at all
// (withoutPullRequests).
func setPullRequestStates() []EnumeratedValue {
	return valuesFrom(pullRequestsContract, pullRequestStateWords()...)
}

func setMergeStates() []EnumeratedValue {
	return valuesFrom(pullRequestsContract, mergeStateWords()...)
}
