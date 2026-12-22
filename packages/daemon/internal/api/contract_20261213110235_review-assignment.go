package api

import "github.com/sjawhar/legion/daemon/internal/supervise"

// 20261213110235 review-assignment: an architect of a tree assigns the reviewer of an issue of the
// tree a pull request at a head, and that reviewer launches on it. `POST /legion/v1/reviews/assign`
// takes `api.ReviewAssignRequest` (`grantId`; `issue`, the reviewer's issue; `repo`, that issue's
// own repository; `pullRequest`, the number; and `head`, the full commit ID the reviewer reviews)
// and answers the empty object (AnswerEmptyObject). It records the assignment
// (record.ReviewAssignment, migration `20261213104702_review_assignments`, which is no part of this
// number) at the issue's generation and its tree's run that its architect was read at, beside the
// issue's own pull request the write read, replacing the issue's last one; each clear of a
// generation that covers the issue, a next change's among them, deletes it, a moved generation or
// tree run reads none, and so does an issue whose own pull request is no longer the one it was
// written beside. A reviewer's launch reviews the issue's own pull request while it is open, else
// the assigned pull request at the assigned head over the base GitHub answers for it at that head
// (`LEGION_REVIEW_HEAD`, `LEGION_REVIEW_BASE`), else the issue's own merged or closed pull request.
// An assigned pull request GitHub answers at another head waits, charged nothing, for the
// architect's next assignment for at most three hours and five minutes from the launch, then fails
// the launch, charged; a claim whose launch budget that refusal spends fails under a cause of its
// own, `assigned_head_moved` (supervise.CauseAssignedHeadMoved), which a claim view's
// `failure.cause` and `pendingCause` of `GET /legion/v1/state` and the issue record carry. Once it
// records an assignment the route retries a reviewer of the issue that failed under that cause, and
// no other failed reviewer; where the daemon's stop refuses that retry, the assignment stays
// recorded and the route answers `503 DAEMON_STOPPING`, so the architect assigns it again once the
// daemon is back. A reviewer's process at another head is started again at the assigned one at the
// end of its turn and before the daemon hands it a task. The route takes an architect's grant alone
// (`403 ARCHITECT_REQUIRED`, the reviewer's own grant among them), whose claim is an architect of
// the issue's tree now (`403 ISSUE_OUTSIDE_TREE`; `404 ISSUE_NOT_FOUND` where the daemon records no
// such issue), and refuses, among others, a head that is no full commit ID (`400 INVALID_HEAD`), no
// pull request (`400 INVALID_PULL_REQUEST`), a repository other than the issue's own (`409
// REVIEW_REPOSITORY_MISMATCH`), an issue whose own pull request is open (`409
// OWN_PULL_REQUEST_OPEN`), a pull request an issue records or links (`409 PULL_REQUEST_RECORDED`),
// one GitHub does not know (`404 PULL_REQUEST_NOT_FOUND`), one whose head lives in a fork (`409
// PULL_REQUEST_FROM_FORK`) or that GitHub answers at another head (`409 HEAD_NOT_CURRENT`), a
// GitHub read that fails (`502 GITHUB_UNREAD`), and an issue that left its generation, or whose
// tree left its run, while the route read GitHub (`409 REVIEW_ASSIGNMENT_STALE`); each refusal
// records nothing. Why: an architect asks a reviewer of its tree to approve the exact head of a
// pull request no record names, and a reviewer launch read only its own issue's pull request, so
// that reviewer was refused at each launch. A plugin below this entry calls no such route, and a
// daemon below it answers the route with the catch-all `404`. A reader below it parses the four
// cause fields with a `z.enum` of the words before and refuses the whole body for another, so a
// caller whose contract is below it is served `launch_refused` in place of `assigned_head_moved`
// (the cyber-policy entry's one value strip, withoutUnadmittedFailureCauses, which holds back every
// cause word a later entry adds, so this entry adds no row of its own): the refusal is a launch the
// daemon refused until the budget ran out, which is what such a reader was told of it before. The
// way back of migration `20261213104702_review_assignments` writes `launch_refused` over the word in
// claims.failure_cause, so the release before never serves it. No other route, request, key or
// value moves; the merge route's checks of an approval do not change.
const reviewAssignmentContract = 20261213110235

// assignedHeadMovedCause is `assigned_head_moved` as the four cause fields of a claim view take it,
// a value this entry adds to each of those rows of answers.go's failureCauses, as
// cyberPolicyCause adds `cyber_policy`.
var assignedHeadMovedCause = []EnumeratedValue{{Value: string(supervise.CauseAssignedHeadMoved), Since: reviewAssignmentContract}}

func init() {
	registerEntry(contractEntry{
		id: reviewAssignmentContract, slug: "review-assignment",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/reviews/assign"}}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "architect.failure.cause", values: assignedHeadMovedCause},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.failure.cause", values: assignedHeadMovedCause},
			{answer: AnswerState, keyPath: issueKeyPath + "architect.pendingCause", values: assignedHeadMovedCause},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.pendingCause", values: assignedHeadMovedCause},
		},
	})
}
