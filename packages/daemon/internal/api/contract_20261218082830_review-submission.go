package api

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261218082830 review-submission: a role submits its review through the daemon, which records
// whose review it is, so no review body carries a Legion footer and none is read. `POST
// /legion/v1/reviews/submit` takes `api.ReviewSubmitRequest` (`grantId`; `event`, one of
// `approve`, `request_changes` and `comment`; `body`, required but for an approval; `comments`,
// optional inline findings, each `path`, `line`, `side` (`LEFT` or `RIGHT`, optional) and `body`;
// `pullRequest`, optional `{repo, number}`; `head`, the optional reviewed commit) and answers
// `{reviewId, head}` (AnswerReviewSubmit). A supplied head must match the recorded head. An older
// caller that omits it uses the record's head. The daemon posts the review as the review App on the grant's
// task's own pull request, or on the one `pullRequest` names where the issue links it and the task
// works the issue's links, or where a review assignment of the issue records it, and records the
// review's id beside the claim, the claim's session, that head and the claim's entry
// (record.SubmittedReview, migration `20261217084901_submitted_reviews`, which is no part of this
// number). A retry recovers an exact, uniquely owned review. After an unknown create outcome,
// including a 5xx, no new review is posted for two minutes while the retry finds no match.
// After that bound it lists again and posts only if no match exists. This is a best-effort policy,
// not proof the create failed: a review invisible past the bound can leave an extra review that
// no submission records, so it decides no round. A definite 4xx permits an immediate retry.
// Refusals: `400
// REVIEW_EVENT_INVALID`, `400 REVIEW_BODY_REQUIRED`, `400 REVIEW_COMMENT_INVALID`, `403
// REVIEW_ROLE_FORBIDDEN` (only the reviewer and a role whose step is of the type review submit
// one; the controller's grant neither), `404 ISSUE_NOT_FOUND`, `409 REVIEW_NO_PULL_REQUEST`, `409
// REVIEW_PULL_REQUEST_NOT_ASSIGNED`, `409 REVIEW_HEAD_MOVED`, `409 REVIEW_RERUN_ENTRY_NOT_SERVED`
// (the claim's step runs again at its task's merge, and the claim serves another entry than that
// rerun's; nothing is recorded or posted), `409 REVIEW_SUBMISSION_AMBIGUOUS`
// (the review may already be posted, but no unique exact candidate proves whose it is), and
// `502 GITHUB_WRITE_FAILED`. The state's and the issue
// record's `issues.<key>` gain `submittedReviews`, each `{repo, number, reviewId, event, head,
// claim, session, entry, submittedAt}`, newest first, absent for an issue with none; a caller below
// this entry is served neither key. Why: the review App's login is shared by every role that
// reviews and by the controller, and a footer in a review's body was the only thing that said whose
// a review was and which head it read; now the daemon's own record says it, and a review-App review
// the daemon did not submit for the reviewer decides no round. A daemon below this entry answers
// the route with the catch-all `404`.
const reviewSubmissionContract = 20261218082830

const AnswerReviewSubmit AnswerID = "review-submit"

func init() {
	registerEntry(contractEntry{
		id: reviewSubmissionContract, slug: "review-submission",
		bands: []stateNarrowing{{contract: reviewSubmissionContract, issue: withoutSubmittedReviews, dropped: "the issue's submitted reviews"}},
		answers: []Answer{
			{ID: AnswerReviewSubmit, Routes: []string{"POST /legion/v1/reviews/submit"}, Since: reviewSubmissionContract},
		},
		identityAnswers: []AnswerID{AnswerReviewSubmit},
	})
}

// SubmittedReviewView is one review the daemon submitted for a claim of the issue
// (record.SubmittedReview): the pull request, GitHub's review id, the event, the head the review
// was posted at, the claim and the session that claim registered, the entry the claim served, and
// when GitHub took it (the time the daemon recorded it, where GitHub gave none).
type SubmittedReviewView struct {
	Repo        string             `json:"repo"`
	Number      int                `json:"number"`
	ReviewID    int64              `json:"reviewId"`
	Event       record.ReviewEvent `json:"event"`
	Head        string             `json:"head"`
	Claim       string             `json:"claim"`
	Session     string             `json:"session"`
	Entry       int64              `json:"entry"`
	SubmittedAt time.Time          `json:"submittedAt"`
}

// SubmittedReviewViewsOf is reviews as the issue record serves them, in their order, nil for none.
func SubmittedReviewViewsOf(reviews []record.SubmittedReview) []SubmittedReviewView {
	var views []SubmittedReviewView
	for _, review := range reviews {
		at := review.SubmittedAt
		if at.IsZero() {
			at = review.RecordedAt
		}
		views = append(views, SubmittedReviewView{Repo: review.Repo, Number: review.Number, ReviewID: review.ReviewID, Event: review.Event,
			Head: review.Head, Claim: string(review.Claim), Session: review.Session, Entry: review.Entry, SubmittedAt: at.UTC()})
	}
	return views
}

func withoutSubmittedReviews(issue Issue) (Issue, bool) {
	changed := len(issue.SubmittedReviews) != 0
	issue.SubmittedReviews = nil
	return issue, changed
}
