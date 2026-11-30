// Package verdict decides what the required check legion-verdict concludes on one head, from what
// the daemon recorded of that head: R4's table and its refusals. It reads nothing and writes
// nothing, so the writer (the daemon's writeVerdictOver), the merge-group write and the sweep all
// decide a head by this one rule.
//
// On a head no Legion issue owns, the verdict is the last review at the head of the entry's
// ci_reviewer, the side reviewer's verdict where the entry takes side reviews, or a person's
// approval. A person is an account of type User with write access to the repository.
//
// On a head a Legion issue owns, only the steps of the task's plan can pass the head, and no
// approval of anyone's is a verdict there; this release reads no step yet, so such a head never
// concludes success. A refusal still holds on it.
//
// A refusal at a head beats every approval there: the CI reviewer's request for changes, the side
// reviewer's changes, or a person's last review at the head asking for changes. A person's refusal
// stands on every kind of head until that person approves the same head, and a comment lifts
// nothing. A head that holds no verdict and no refusal concludes nothing, and nothing is written on
// it, so it cannot merge.
package verdict

import (
	"strings"
	"time"
)

// CheckName is the name of the required check the daemon writes, as a check run and, over a commit
// status of the same name another writer of the App left, as a commit status.
const CheckName = "legion-verdict"

// Conclusion is what legion-verdict concludes on a head: success, failure, or None, which writes no
// check.
type Conclusion string

const (
	None    Conclusion = ""
	Success Conclusion = "success"
	Failure Conclusion = "failure"
)

// The review states that decide, as intake spells a GitHub review's state; every other state (a
// comment) decides nothing. StateDismissed is the row GitHub's dismissal of a review leaves under
// that review's id: GitHub never submits a dismissed review again, so a dismissed approval decides
// nothing (withdrawn).
const (
	StateApproved         = "approved"
	StateChangesRequested = "changes_requested"
	StateDismissed        = "dismissed"
)

// Word is the side reviewer's verdict on a head, the reviewer a controller named. The store records
// it as it is (store.VerdictWord).
type Word string

const (
	ReviewerApprove Word = "approve"
	ReviewerChanges Word = "changes"
)

// Review is one review of the pull request, delivered by webhook or read by the writers' sweep: the
// head it read, its author, whether its author is a person (an account of type User with write
// access), its state, and GitHub's id of it and when GitHub says it was submitted, by which it is
// ordered among the author's reviews (record.ReviewOrder).
type Review struct {
	Head        string
	Author      string
	Person      bool
	State       string
	GitHubID    int64
	SubmittedAt time.Time
}

// Inputs is what the daemon recorded of one head of a verdict repository's pull request.
type Inputs struct {
	// Head is the commit decided.
	Head string
	// Legion is whether a Legion issue owns the head (a legion/<KEY> head, or a task branch
	// legion/<KEY>.<slug>), of this daemon's project or another's.
	Legion bool
	// CIReviewer is the bot login the repository's entry names as its ci_reviewer, "" for none.
	CIReviewer string
	// SideReviews is whether the entry takes side reviews, and Side the side reviewer's verdict at
	// the head ("" for none).
	SideReviews bool
	Side        Word
	// Reviews is every review of the pull request the daemon recorded, in the order it recorded
	// them, which can differ from GitHub's when a delivery comes again later; only those at Head
	// are read, and each author's last is taken by GitHub's order (later).
	Reviews []Review
}

// Decide is legion-verdict's conclusion on in.Head.
func Decide(in Inputs) Conclusion {
	refused, approved := personsAt(in)
	// The CI reviewer's request for changes refuses every kind of head; its approval is a verdict on
	// a head no Legion issue owns alone.
	ci := ciReviewerAt(in)
	refused = refused || ci == StateChangesRequested
	if in.Legion {
		// No approval is a verdict on a Legion head: only the steps of its task's plan are, and
		// this release reads none of them.
		approved = false
	} else {
		approved = approved || ci == StateApproved
		if in.SideReviews {
			refused = refused || in.Side == ReviewerChanges
			approved = approved || in.Side == ReviewerApprove
		}
	}
	switch {
	case refused:
		return Failure
	case approved:
		return Success
	}
	return None
}

// personsAt is whether a person's last deciding review at the head refuses it, and whether one
// approves it. Each author's last approval or request for changes at the head is that author's
// word, so a person's refusal is lifted by the same login's later approval alone; the CI
// reviewer's reviews are read apart (ciReviewerAt). An approval GitHub dismissed is no word at all.
func personsAt(in Inputs) (refused, approved bool) {
	withdrawn := withdrawnApprovals(in)
	last := map[string]Review{}
	for _, review := range in.Reviews {
		if review.Head != in.Head || !counts(review, withdrawn) || isCIReviewer(in, review.Author) {
			continue
		}
		if kept, ok := last[review.Author]; !ok || later(review, kept) {
			last[review.Author] = review
		}
	}
	for _, review := range last {
		refused = refused || review.Person && review.State == StateChangesRequested
		approved = approved || review.Person && review.State == StateApproved
	}
	return refused, approved
}

// ciReviewerAt is the state of the entry's ci_reviewer's last deciding review at the head, "" for
// none. An approval GitHub dismissed is none.
func ciReviewerAt(in Inputs) string {
	withdrawn := withdrawnApprovals(in)
	var kept Review
	found := false
	for _, review := range in.Reviews {
		if review.Head == in.Head && counts(review, withdrawn) && isCIReviewer(in, review.Author) && (!found || later(review, kept)) {
			kept, found = review, true
		}
	}
	return kept.State
}

// withdrawnApprovals is GitHub's id of each review in.Reviews holds a dismissal of. A review with
// no id can be matched to no dismissal.
func withdrawnApprovals(in Inputs) map[int64]bool {
	withdrawn := map[int64]bool{}
	for _, review := range in.Reviews {
		if review.State == StateDismissed && review.GitHubID != 0 {
			withdrawn[review.GitHubID] = true
		}
	}
	return withdrawn
}

// counts is whether review decides anything: an approval or a request for changes, but not an
// approval GitHub dismissed (withdrawn). A dismissed request for changes still refuses, since only
// its author's approval lifts a person's refusal.
func counts(review Review, withdrawn map[int64]bool) bool {
	return deciding(review.State) && (review.State != StateApproved || !withdrawn[review.GitHubID])
}

// later is whether review replaces kept as its author's last: GitHub submitted it after kept, or
// neither is ordered before the other and the daemon recorded it after.
func later(review, kept Review) bool {
	return !after(kept, review)
}

// after is whether GitHub submitted a after b, by record.ReviewOrder.After's rule: the submission
// times decide where both reviews carry one and they differ, and GitHub's ids otherwise. The rule
// is written out here because this package imports no record: the store reads its words and
// conclusions, and record's own tests read the store. TestReviewsAreOrderedAsTheRecordOrdersThem
// holds the two rules alike.
func after(a, b Review) bool {
	if !a.SubmittedAt.IsZero() && !b.SubmittedAt.IsZero() && !a.SubmittedAt.Equal(b.SubmittedAt) {
		return a.SubmittedAt.After(b.SubmittedAt)
	}
	return a.GitHubID > b.GitHubID
}

// isCIReviewer is whether author is the entry's ci_reviewer, compared without case as GitHub
// compares logins: the configuration keeps the login as an operator spelled it. Its reviews are
// read apart from a person's on every kind of head (ciReviewerAt): on a Legion head its request
// for changes refuses the head and its approval decides nothing (Decide).
func isCIReviewer(in Inputs, author string) bool {
	return in.CIReviewer != "" && strings.EqualFold(author, in.CIReviewer)
}

// deciding is whether a review in state decides anything.
func deciding(state string) bool {
	return state == StateApproved || state == StateChangesRequested
}
