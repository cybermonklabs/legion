package workflow

import (
	"maps"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func reviewerKey(login string) string { return strings.ToLower(login) }

func legacyReview(pr *record.PullRequest) record.ReviewerReview {
	return record.ReviewerReview{Seen: pr.ReviewSeen, Applied: pr.ReviewApplied,
		CopiedHead: pr.ReviewAppliedHead, Fences: pr.ReviewFences, Direct: pr.DirectReview}
}

func reviewBy(pr *record.PullRequest, author string) record.ReviewerReview {
	if pr.ReviewerReviews == nil {
		return legacyReview(pr)
	}
	return pr.ReviewerReviews[author]
}

func putReviewerReview(pr *record.PullRequest, author string, vote record.ReviewerReview) {
	if pr.ReviewerReviews == nil {
		pr.ReviewerReviews = make(map[string]record.ReviewerReview)
	}
	pr.ReviewerReviews[author] = vote
}

func seeReviewerReview(pr *record.PullRequest, author string, order record.ReviewOrder, direct *record.DirectReview) {
	vote := reviewBy(pr, author)
	vote.Seen = order
	if direct != nil {
		vote.Direct = direct
	}
	putReviewerReview(pr, author, vote)
	if order.After(pr.ReviewSeen) {
		pr.ReviewSeen = order
		if direct != nil {
			pr.DirectReview = direct
		}
	}
}

// A copied review does not fence a review of a head the target has since moved to.
func takesReview(pr *record.PullRequest, vote record.ReviewerReview, head string, order record.ReviewOrder) bool {
	if order.ID == 0 {
		return true
	}
	if fence, ok := vote.Fences[head]; ok && !order.After(fence) {
		return false
	}
	left := vote.CopiedHead != "" && vote.CopiedHead != pr.HeadSHA && head == pr.HeadSHA
	return left || vote.Applied == (record.ReviewOrder{}) || order.After(vote.Applied)
}

func applyReviewOrder(vote *record.ReviewerReview, order record.ReviewOrder, copiedHead string) {
	if at, prior := vote.CopiedHead, vote.Applied; at != "" && !order.After(prior) {
		if fence, ok := vote.Fences[at]; !ok || prior.After(fence) {
			vote.Fences = maps.Clone(vote.Fences)
			if vote.Fences == nil {
				vote.Fences = make(map[string]record.ReviewOrder)
			}
			vote.Fences[at] = prior
		}
	}
	vote.Applied, vote.CopiedHead = order, copiedHead
}

func applyReviewerVote(pr *record.PullRequest, author string, order record.ReviewOrder, head, copiedHead string, decision *record.ReviewDecision, entry int64) {
	vote := reviewBy(pr, author)
	if order.ID != 0 {
		applyReviewOrder(&vote, order, copiedHead)
		// Keep the old marks readable by releases that do not know reviewer identities.
		legacy := legacyReview(pr)
		if takesReview(pr, legacy, head, order) {
			applyReviewOrder(&legacy, order, copiedHead)
			pr.ReviewApplied, pr.ReviewAppliedHead, pr.ReviewFences = legacy.Applied, legacy.CopiedHead, legacy.Fences
		}
	}
	vote.Decision, vote.Entry, vote.Dismissed = decision, entry, false
	putReviewerReview(pr, author, vote)
}

// A request for changes wins over any approval. An approval that stands wins over an approval of
// other code. Between standing approvals, the assigned reviewer's approval takes effect without
// the extra completion check that a person's approval needs.
func effectiveReview(pr *record.PullRequest, entry int64, current *record.ReviewDecision, waiting bool) *record.ReviewDecision {
	// An approval cannot supersede an old request whose reviewer the record cannot identify.
	if current != nil && current.State == "changes_requested" && current.Author == "" {
		return current
	}
	var best *record.ReviewDecision
	var bestOrder record.ReviewOrder
	bestRank, bestAuthor := 0, ""
	standingHead := pr.HeadSHA
	if standingHead != "" && classify.CodeOnItsWay(*pr) {
		standingHead = ""
	}
	for author, vote := range pr.ReviewerReviews {
		d := vote.Decision
		if d == nil || vote.Entry != entry {
			continue
		}
		if vote.Dismissed {
			if waiting && d.State == "changes_requested" && sameReview(d, current) {
				return current // The handoff still needs the request that put it in attestation wait.
			}
			continue
		}
		rank := 1
		if d.State == "changes_requested" {
			rank = 4
		} else if d.Head != "" && d.Head == standingHead {
			rank = 2
			if !d.Person {
				rank = 3
			}
		}
		order := vote.Applied
		if rank > bestRank || rank == bestRank && (order.SubmittedAt.After(bestOrder.SubmittedAt) ||
			order.SubmittedAt.Equal(bestOrder.SubmittedAt) && (d.ReviewID > best.ReviewID || d.ReviewID == best.ReviewID && author < bestAuthor)) {
			best, bestOrder, bestRank, bestAuthor = d, order, rank, author
		}
	}
	if sameReview(best, current) {
		return current
	}
	if best == nil {
		return nil
	}
	selected := *best
	return &selected
}

func sameReview(a, b *record.ReviewDecision) bool {
	return a == b || a != nil && b != nil && a.ReviewID == b.ReviewID && a.State == b.State &&
		a.Author == b.Author && a.Head == b.Head && a.Person == b.Person && a.Body == b.Body
}

// retireReview also marks votes that have not been selected. Otherwise dismissing the winner
// later would bring back a dismissed runner-up.
func retireReview(pr *record.PullRequest, id int64) (entry int64, found, changed bool) {
	for author, vote := range pr.ReviewerReviews {
		if vote.Decision != nil && vote.Decision.ReviewID == id {
			if vote.Dismissed {
				return vote.Entry, true, false
			}
			vote.Dismissed = true
			putReviewerReview(pr, author, vote)
			return vote.Entry, true, true
		}
	}
	return 0, false, false
}

func nameReviewTarget(pr *record.PullRequest, selected, prior *record.ReviewDecision) *record.ReviewDecision {
	if selected != nil && selected != prior {
		selected.PullRequest = &record.StepPullRequest{Repo: pr.Repo, Number: pr.Number}
	}
	return selected
}
