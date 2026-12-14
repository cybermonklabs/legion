package api

// 20261214135022 review-assignment: an architect of a tree assigns the reviewer of an issue of the
// tree a pull request at a head, and that reviewer launches on it. `POST /legion/v1/reviews/assign`
// takes `api.ReviewAssignRequest` (`grantId`; `issue`, the reviewer's issue; `repo`, that issue's
// own repository; `pullRequest`, the number; and `head`, the full commit ID the reviewer reviews)
// and answers the empty object (AnswerEmptyObject). The reviewer it assigns is the claim that
// works the reviewer's step of the issue: the agent of the one review step the issue runs, else the
// reviewer's own claim. Its own pull request is the pull request of the task its run reviews, else
// the issue's merge pull request. It records the assignment (record.ReviewAssignment, migration
// `20261213104702_review_assignments`, which is no part of this number) at the issue's generation
// and its tree's run that its architect was read at, beside the reviewer's own pull request the
// write read, replacing the issue's last one; each clear of a generation that covers the issue, a
// next change's among them, deletes it, a moved generation or tree run reads none, and so does a
// reviewer whose own pull request is no longer the one it was written beside. A reviewer's launch
// reviews its own pull request while it is open, else the assigned pull request at the assigned
// head over the base GitHub answers for it at that head (`LEGION_REVIEW_HEAD`,
// `LEGION_REVIEW_BASE`), else its own merged or closed pull request. An assigned pull request
// GitHub answers at another head waits, charged nothing, for the architect's next assignment for
// at most three hours and five minutes from the launch, then fails the launch, charged; once it
// records an assignment the route retries the reviewer it assigns where it failed so, and no other
// failed reviewer. A reviewer's process at another head is started again at the assigned one at
// the end of its turn and before the daemon hands it a task. The route takes an architect's grant
// alone (`403 ARCHITECT_REQUIRED`, the reviewer's own grant among them), whose claim is an
// architect of the issue's tree now (`403 ISSUE_OUTSIDE_TREE`; `404 ISSUE_NOT_FOUND` where the
// daemon records no such issue), and refuses, among others, a head that is no full commit ID (`400
// INVALID_HEAD`), no pull request (`400 INVALID_PULL_REQUEST`), a repository other than the
// issue's own (`409 REVIEW_REPOSITORY_MISMATCH`), an issue whose reviewers work the review steps of
// two or more of its tasks now (`409 REVIEWER_AMBIGUOUS`), a reviewer whose own pull request is
// open (`409 OWN_PULL_REQUEST_OPEN`), a pull request an issue records or links (`409
// PULL_REQUEST_RECORDED`), one GitHub does not know (`404 PULL_REQUEST_NOT_FOUND`), one whose head
// lives in a fork (`409 PULL_REQUEST_FROM_FORK`) or that GitHub answers at another head (`409
// HEAD_NOT_CURRENT`), a GitHub read that fails (`502 GITHUB_UNREAD`), and an issue that left its
// generation, or whose tree left its run, while the route read GitHub (`409
// REVIEW_ASSIGNMENT_STALE`); each refusal records nothing. Why: an architect asks a reviewer of
// its tree to approve the exact head of a pull request no record names, and a reviewer launch read
// only its own pull request, so that reviewer was refused at each launch. A plugin below this
// entry calls no such route, and a daemon below it answers the route with the catch-all `404`. No
// other route, request, key or value moves; the merge route's checks of an approval do not change.
const reviewAssignmentContract = 20261214135022

func init() {
	registerEntry(contractEntry{
		id: reviewAssignmentContract, slug: "review-assignment",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/reviews/assign"}}},
	})
}
