package api

// 20261213110235 review-assignment: an architect of a tree assigns the reviewer of an issue of the
// tree a pull request at a head, and that reviewer launches on it. `POST /legion/v1/reviews/assign`
// takes `api.ReviewAssignRequest` (`grantId`; `issue`, the reviewer's issue; `repo`, that issue's
// own repository; `pullRequest`, the number; and `head`, the full commit ID the reviewer reviews)
// and answers the empty object (AnswerEmptyObject). It records the assignment
// (record.ReviewAssignment, migration `20261213104702_review_assignments`, which is no part of this
// number), replacing the issue's last one; each clear of a generation that covers the issue,
// a next change's among them, deletes it. While the issue records no pull request of its own, its
// reviewer's launch reviews the assigned pull request at the assigned head over the base GitHub
// answers for it at that head (`LEGION_REVIEW_HEAD`, `LEGION_REVIEW_BASE`), and a head GitHub no
// longer answers is a wait, never another head; the issue's own pull request still comes first.
// A reviewer's process at another head is started again at the assigned one at the end of its
// turn and before the daemon hands it a task. The route takes an architect's grant alone (`403
// ARCHITECT_REQUIRED`, the reviewer's own grant among them), whose claim is an architect of the
// issue's tree now (`403 ISSUE_OUTSIDE_TREE`; `404 ISSUE_NOT_FOUND` where the daemon records no
// such issue), and refuses
// a head that is no full commit ID (`400 INVALID_HEAD`), no pull request (`400
// INVALID_PULL_REQUEST`), a repository other than the issue's own (`409
// REVIEW_REPOSITORY_MISMATCH`), a pull request an issue records or links (`409
// PULL_REQUEST_RECORDED`), one GitHub does not know (`404 PULL_REQUEST_NOT_FOUND`) or answers at
// another head (`409 HEAD_NOT_CURRENT`), and a GitHub read that fails (`502 GITHUB_UNREAD`); each
// refusal records nothing. Why: an architect asks a reviewer of its tree to approve the exact head
// of a pull request no record names, and a reviewer launch read only its own issue's pull request,
// so that reviewer was refused at each launch. A plugin below this entry calls no such route, and
// a daemon below it answers the route with the catch-all `404`. No other route, request, key or
// value moves; the merge route's checks of an approval do not change.
const reviewAssignmentContract = 20261213110235

func init() {
	registerEntry(contractEntry{
		id: reviewAssignmentContract, slug: "review-assignment",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/reviews/assign"}}},
	})
}
