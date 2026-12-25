package workflow

import (
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type reviewCountScope struct {
	start                 time.Time
	held                  record.HeldReviewApproval
	claim                 claim.Token
	entry                 int64
	appLogin              string
	commentReviews        bool
	inactive              bool
	waitingToStart        bool
	waitingForAttestation bool
}

func (s reviewCountScope) isApp(f record.ReviewFact) bool {
	return f.Author == record.LegacyAppReviewAuthor || s.appLogin != "" && strings.EqualFold(f.Author, s.appLogin)
}

func (s reviewCountScope) reviewedHead(f record.ReviewFact) string {
	if s.isApp(f) && (f.AppHead != "" || f.Author != record.LegacyAppReviewAuthor) {
		return f.AppHead
	}
	return f.Head
}

func (s reviewCountScope) reviewAuthor(f record.ReviewFact) string {
	if f.Author == record.LegacyAppReviewAuthor && s.appLogin != "" {
		return strings.ToLower(s.appLogin)
	}
	return f.Author
}

func unknownReviewAuthor(author string) bool {
	return author == "" || author == record.LegacyUnattributedReviewAuthor || author == record.LegacyAppReviewAuthor
}

func (s reviewCountScope) candidate(f record.ReviewFact) bool {
	// Comment-mode App dismissals, like its submissions, do not decide the round.
	if s.isApp(f) && s.commentReviews {
		return false
	}
	if f.Dismissed {
		// A migrated ID-only dismissal marks only that review, not an author's vote.
		return f.Author != "" && !f.SubmittedAt.IsZero()
	}
	if f.Author == record.LegacyAppReviewAuthor && f.AppClaim == "" {
		// The old daemon had already accepted this App decision. With no submission
		// record, trust the display only in that round on its original pull request.
		return true
	}
	if s.isApp(f) {
		return s.claim != "" && f.AppClaim == s.claim
	}
	return f.CanWrite
}

func (s reviewCountScope) votes(f record.ReviewFact, own bool) bool {
	if f.Dismissed || f.State == "" {
		return false
	}
	if f.Author == record.LegacyAppReviewAuthor {
		return !s.waitingToStart && !f.RecordedAt.Before(s.start) && (f.AppEntry == 0 || f.AppEntry == s.entry)
	}
	if s.isApp(f) {
		return !s.waitingToStart && f.AppEntry != 0 && f.AppEntry == s.entry
	}
	if !f.RecordedAt.Before(s.start) && !reviewPredatesRound(f.SubmittedAt, s.start) {
		return true
	}
	return own && s.held.Head != "" && f.Author == s.held.Author && f.Head == s.held.Head && f.State == "approved"
}

func newerReviewFact(a, b record.ReviewFact) bool {
	return a.SubmittedAt.After(b.SubmittedAt) || a.SubmittedAt.Equal(b.SubmittedAt) && a.ReviewID > b.ReviewID
}

// countReviews reads immutable review facts, including dismissals, before it applies the round
// boundary. Dropping dismissed or earlier-round facts before picking the newest one could revive
// a superseded approval. Other pull requests only supply facts of the target's current head.
func countReviews(s reviewCountScope, target *record.PullRequest, own bool, prior *record.ReviewDecision, sources map[PullRequestKey][]record.ReviewFact, shared map[PullRequestKey]bool) (*record.ReviewDecision, int64) {
	if target == nil {
		return prior, 0
	}
	key := reviewKey(target.Repo, target.Number)
	newest := make(map[string]record.ReviewFact)
	hasPriorVote := prior != nil && prior.ReviewID != 0
	retainPrior := false
	var retainedAuthor string
	for source, facts := range sources {
		if source != key && !shared[source] {
			continue
		}
		for _, f := range facts {
			if source != key && (unknownReviewAuthor(f.Author) || target.HeadSHA == "" || s.reviewedHead(f) != target.HeadSHA) {
				continue
			}
			if hasPriorVote && f.Dismissed && f.ReviewID == prior.ReviewID && !(s.isApp(f) && s.commentReviews) {
				if s.inactive && !(s.waitingForAttestation && prior.State == "changes_requested") {
					return nil, 0
				}
				retainPrior = s.waitingForAttestation && prior.State == "changes_requested"
				retainedAuthor = s.reviewAuthor(f)
			}
			if s.inactive || !s.candidate(f) {
				continue
			}
			author := s.reviewAuthor(f)
			if old, ok := newest[author]; !ok || newerReviewFact(f, old) {
				newest[author] = f
			}
		}
	}
	if s.inactive {
		return prior, 0
	}
	var best record.ReviewFact
	bestHead := ""
	bestRank := 0
	refusal := ""
	var appID int64
	standingHead := target.HeadSHA
	if standingHead != "" && classify.CodeOnItsWay(*target) {
		standingHead = ""
	}
	cleanFrom, pendingFrom := target.ReviewForward()
	for _, f := range newest {
		if !s.votes(f, own) {
			continue
		}
		head, app := s.reviewedHead(f), s.isApp(f)
		if app && f.State == "approved" && head != target.HeadSHA && (head == "" || head != cleanFrom && head != pendingFrom) {
			refusal = reviewHeadRefusal(head, target.HeadSHA)
			continue
		}
		if app && f.Author != record.LegacyAppReviewAuthor {
			appID = f.ReviewID
		}
		rank := 1
		switch {
		case f.State == "changes_requested":
			rank = 4
			if unknownReviewAuthor(f.Author) {
				rank = 5 // An old request with no recorded author still blocks this round.
			}
		case head != "" && head == standingHead:
			rank = 2
			if app {
				rank = 3
			}
		}
		if rank > bestRank || rank == bestRank && (newerReviewFact(f, best) ||
			f.SubmittedAt.Equal(best.SubmittedAt) && f.ReviewID == best.ReviewID && f.Author < best.Author) {
			best, bestHead, bestRank = f, head, rank
		}
	}
	if retainPrior {
		if latest, found := newest[retainedAuthor]; !found || latest.Dismissed && latest.ReviewID == prior.ReviewID {
			return prior, appID
		}
	}
	if bestRank == 0 {
		if prior != nil && prior.State == "" && prior.Refused == refusal {
			return prior, appID // Keep the stuck-notice marks for an unchanged refusal.
		}
		if refusal != "" {
			return &record.ReviewDecision{Refused: refusal}, appID
		}
		return nil, appID
	}
	selected := record.ReviewDecision{State: best.State, Body: best.Body, Head: bestHead,
		Person: !s.isApp(best), ReviewID: best.ReviewID, Author: best.Author}
	if unknownReviewAuthor(best.Author) {
		selected.Author = "" // Preserve the identity and notice marks of the old display.
	}
	if sameReview(&selected, prior) {
		return prior, appID
	}
	return &selected, appID
}

func sameReview(a, b *record.ReviewDecision) bool {
	return a == b || a != nil && b != nil && a.ReviewID == b.ReviewID && a.State == b.State &&
		a.Author == b.Author && a.Head == b.Head && a.Person == b.Person && a.Body == b.Body
}

func nameReviewTarget(pr *record.PullRequest, selected, prior *record.ReviewDecision) *record.ReviewDecision {
	if selected != nil && selected != prior {
		selected.PullRequest = &record.StepPullRequest{Repo: pr.Repo, Number: pr.Number}
	}
	return selected
}
