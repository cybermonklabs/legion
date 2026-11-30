// Package verdict decides what the required check legion-verdict concludes on one head, from what
// the daemon recorded of that head: R4's table and its refusals. It reads nothing and writes
// nothing, so the writer (the daemon's writeVerdictOver), the merge-group write and the sweep all
// decide a head by this one rule.
//
// On a head no Legion issue owns, the verdict is the last review at the head of the entry's
// ci_reviewer, the side reviewer's verdict where the entry takes side reviews, or a person's
// approval. A person is an account of type User with write access to the repository.
//
// On a head a Legion issue owns, the verdict follows the checks of the task and the steps of its
// plan (Steps), as R4 states them: the head concludes success only when each check of the task
// reads yes at that head, whatever steps the plan names, and every review step's agent approved
// that head, so every testing step passed there too. Each is read at the head alone, so a step's
// pass at an earlier commit counts at no later head; the daemon reads no diff and no maker of a
// commit. No approval of anyone's is a verdict on such a head.
//
// A refusal at a head beats every approval there: a check of the task reading no, a review step's
// changes, the CI reviewer's request for changes, the side reviewer's changes, or a person's last
// review at the head asking for changes. A person's refusal stands on every kind of head until
// that person approves the same head, and a comment lifts nothing. A head that holds no verdict
// and no refusal concludes nothing, and nothing is written on it, so it cannot merge.
package verdict

import (
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/plan"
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

// The states of a check at a head, as Dispatch publishes them (check.state_changed): a testing
// step passes on yes alone, fails on no, and waits on any other.
const (
	StateYes     = "yes"
	StateNo      = "no"
	StateUnknown = "unknown"
)

// Word is a review step's verdict on a head, its agent's, or the side reviewer's a controller
// named. The store records it as it is (store.VerdictWord).
type Word string

const (
	ReviewerApprove Word = "approve"
	ReviewerChanges Word = "changes"
)

// Step is one step of the task's plan on a Legion head, as the writer reads it at Inputs.Head: its
// type (plan.Type) and, for a step of the type review, its agent's verdict at the head, "" for
// none.
type Step struct {
	Type    plan.Type
	Verdict Word
}

// Check is the state of one check of the head's set at the head, "" where the daemon holds none.
type Check struct {
	Name, State string
}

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
	// legion/<KEY>.<slug>), of this daemon's project or another's. Steps and Checks are that
	// issue's where this daemon's project holds it, and read on no other head.
	Legion bool
	// Steps are the steps of the task's plan, in its order: none for another project's issue,
	// whose steps this daemon holds none of.
	Steps []Step
	// Checks is each check of the task's set with its state at the head, nil where the daemon holds
	// no set there. Each must read yes at the head, whatever steps the plan names, and a testing step
	// passes at a head when they all do: they are the issue's at the head, not one step's.
	Checks []Check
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
		// No approval of anyone's is a verdict on a Legion head: only its checks and the steps of
		// its task's plan are (stepsAt).
		var failed bool
		failed, approved = stepsAt(in)
		refused = refused || failed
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

// stepsAt is what the checks and the review steps of a Legion head say at the head: failed where a
// check of the task reads no there, whatever steps the plan names, or a review step's agent asked
// for changes there; passed where every step passed there (StepsPassed).
func stepsAt(in Inputs) (failed, passed bool) {
	failed = in.checkReads(StateNo)
	for _, step := range in.Steps {
		failed = failed || step.Type == plan.TypeReview && step.Verdict == ReviewerChanges
	}
	return failed, StepsPassed(in)
}

// StepsPassed is whether every testing and review step of a Legion head's plan passed at the head:
// each check of the task reads yes there, whatever steps the plan names, so every testing step
// passed there too, and every review step's agent approved the head. A head where the daemon holds
// no set of checks has not passed, and nor has a head no Legion issue owns, which has no such
// steps.
func StepsPassed(in Inputs) bool {
	if !in.Legion || in.Checks == nil || !in.everyCheckYes() {
		return false
	}
	for _, step := range in.Steps {
		if step.Type == plan.TypeReview && step.Verdict != ReviewerApprove {
			return false
		}
	}
	return true
}

// everyCheckYes is whether each check of the head's set reads yes at the head: an empty set does.
func (in Inputs) everyCheckYes() bool {
	for _, check := range in.Checks {
		if check.State != StateYes {
			return false
		}
	}
	return true
}

// checkReads is whether a check of the head's set reads state at the head.
func (in Inputs) checkReads(state string) bool {
	for _, check := range in.Checks {
		if check.State == state {
			return true
		}
	}
	return false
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
