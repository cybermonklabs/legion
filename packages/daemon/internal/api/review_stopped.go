package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// StoppedApprovalSubmitter is used only in process by the answer tool, after its head and leak
// checks. The issue, claim and session come from the recorded conversation, not the tool
// arguments, so a stopped agent approves only what its own claim is the reviewer of.
type StoppedApprovalSubmitter interface {
	SubmitStoppedApproval(context.Context, string, claim.Token, string, ReviewSubmitRequest) (ReviewSubmitResponse, error)
	LookupStoppedApproval(context.Context, string, claim.Token, string, ReviewSubmitRequest, time.Time) (ReviewSubmitResponse, error)
}

func (h statingContract) SubmitStoppedApproval(ctx context.Context, issue string, token claim.Token, session string, req ReviewSubmitRequest) (ReviewSubmitResponse, error) {
	if h.reviews == nil {
		return ReviewSubmitResponse{}, errors.New("the daemon's review submission service is unavailable")
	}
	return h.reviews.submitStoppedApproval(ctx, issue, token, session, req)
}

// LookupStoppedApproval is read-only. The answer loop calls it before taking its write gate, so a
// replay of an answer whose approval is already recorded submits nothing a second time. A GitHub
// review that the daemon has not committed is not a positive result.
func (h statingContract) LookupStoppedApproval(ctx context.Context, issue string, token claim.Token, session string,
	req ReviewSubmitRequest, started time.Time,
) (ReviewSubmitResponse, error) {
	s := h.reviews
	if s == nil {
		return ReviewSubmitResponse{}, errors.New("the daemon's review submission record is unavailable")
	}
	if s.pool == nil || s.records == nil {
		return ReviewSubmitResponse{}, errors.New("the daemon's review submission record is unavailable")
	}
	if started.IsZero() || req.Event != record.ReviewApprove || req.Head == "" || req.PullRequest == nil {
		return ReviewSubmitResponse{}, nil
	}
	var c supervise.Claim
	position, err := s.handoffPosition(ctx, issue, claim.RoleReviewer, token, nil, &c, false)
	if err != nil {
		return ReviewSubmitResponse{}, fmt.Errorf("read the stopped reviewer's round: %w", err)
	}
	if !s.isStoppedReviewer(position, c, issue, token, session) ||
		position.run.StartedAt.IsZero() || position.run.StartedAt.After(started) {
		return ReviewSubmitResponse{}, nil
	}
	return s.committedStoppedApproval(ctx, c, position.run, req)
}

func (s *server) submitStoppedApproval(ctx context.Context, issue string, token claim.Token, session string,
	req ReviewSubmitRequest,
) (ReviewSubmitResponse, error) {
	if s.pool == nil || s.records == nil || s.tokens == nil {
		return ReviewSubmitResponse{}, errors.New("the daemon's review submission service is unavailable")
	}
	if issue == "" || token == "" || session == "" || req.Event != record.ReviewApprove || req.Head == "" || req.PullRequest == nil {
		return ReviewSubmitResponse{}, errors.New("a stopped approval requires a recorded reviewer, a pull request and the full head reviewed")
	}
	if refusal := reviewRequestRefusal(req); refusal != nil {
		return ReviewSubmitResponse{}, errors.New(refusal.Message)
	}
	ctx = githubrate.WithCaller(ctx, ReviewSubmitCaller)
	var c supervise.Claim
	position, err := s.handoffPosition(ctx, issue, claim.RoleReviewer, token, nil, &c, false)
	if err != nil {
		return ReviewSubmitResponse{}, fmt.Errorf("read the stopped reviewer's round: %w", err)
	}
	if !s.isStoppedReviewer(position, c, issue, token, session) {
		return ReviewSubmitResponse{}, errors.New("the recorded conversation is not the stopped session of this claim")
	}
	round := position.roleEntry(claim.RoleReviewer)
	if position.standsAt() != phase.Reviewing || position.run.Role != claim.RoleReviewer || position.stepClaim != token ||
		round.Entry.Entry == 0 || position.run.Entry.Entry != round.Entry.Entry {
		if answer, err := s.committedStoppedApproval(ctx, c, position.run, req); err != nil || answer.ReviewID != 0 {
			return answer, err
		}
		return ReviewSubmitResponse{}, errors.New("the stopped claim is not the reviewer of the current round")
	}
	// The target is the claim's OWN recorded pull request: naming the caller's pull request here
	// would let reviewTarget resolve another of the issue's linked pull requests or its active
	// review assignment, which a stopped session may not approve. The equality checks below then
	// refuse a request that names anything but that record.
	target, refusal, err := s.reviewTarget(ctx, position, claim.RoleReviewer, nil)
	if err != nil {
		return ReviewSubmitResponse{}, fmt.Errorf("read the stopped reviewer's pull request: %w", err)
	}
	if refusal != nil {
		return ReviewSubmitResponse{}, errors.New(refusal.Message)
	}
	if target.Number != req.PullRequest.Number || !s.sameReviewRepository(target.Repo, req.PullRequest.Repo) ||
		!s.sameReviewRepository(target.Repo, position.issue.Repo) {
		return ReviewSubmitResponse{}, errors.New("a stopped approval may only review the claim's own issue repository and pull request")
	}
	if row := position.roleRow(claim.RoleReviewer); row.HandoffCommit != req.Head || target.HeadSHA != req.Head {
		return ReviewSubmitResponse{}, errors.New("the head the stopped reviewer read is not the recorded pull request head; nothing was posted")
	}
	submitted := record.SubmittedReview{Issue: issue, Repo: target.Repo, Number: target.Number, Head: target.HeadSHA, Event: req.Event,
		Claim: c.Token, Session: c.Session, Entry: round.Entry.Entry, RecordedAt: s.now().UTC()}
	answer, refusal, err := s.recordedReview(ctx, submitted, req, true, target.assignment)
	if err != nil {
		s.log.ErrorContext(ctx, "api: submit a stopped reviewer's approval", "issue", issue, "error", err)
	}
	if refusal != nil {
		return ReviewSubmitResponse{}, errors.New(refusal.Message)
	}
	return answer, err
}

// isStoppedReviewer is the stopped session's authority: the conversation that asks must be this
// claim's own recorded session, in this project and issue, and the claim must have no running process
// or project release hold. A running session's answer, another claim's session, or another project's is none.
func (s *server) isStoppedReviewer(position completionPosition, c supervise.Claim, issue string, token claim.Token, session string) bool {
	return position.issue != nil && session != "" && c.Token == token && c.Project == s.project && c.Issue == issue &&
		c.Session == session && c.RunsNothing() && c.Locator == nil && !c.ProjectReleased()
}

// committedStoppedApproval answers the review this claim's session already had committed for the
// same round, head, pull request and request key, so a replay returns it and submits nothing.
func (s *server) committedStoppedApproval(ctx context.Context, c supervise.Claim, run record.Run, req ReviewSubmitRequest) (ReviewSubmitResponse, error) {
	if run.Role != claim.RoleReviewer || run.Claim != c.Token || run.Entry.Entry == 0 {
		return ReviewSubmitResponse{}, nil
	}
	submitted := record.SubmittedReview{Issue: c.Issue, Claim: c.Token, Session: c.Session, Entry: run.Entry.Entry,
		Repo: req.PullRequest.Repo, Number: req.PullRequest.Number, Head: req.Head, Event: req.Event}
	var answer ReviewSubmitResponse
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		row, err := s.stoppedReviewReceipt(ctx, tx, submitted, req)
		if row != nil && row.ReviewID != 0 {
			answer = ReviewSubmitResponse{ReviewID: row.ReviewID, Head: row.Head}
		}
		return err
	})
	return answer, err
}

func (s *server) stoppedReviewReceipt(ctx context.Context, tx pgx.Tx, submitted record.SubmittedReview, req ReviewSubmitRequest) (*record.SubmittedReview, error) {
	keys := []string{reviewRequestKey(submitted, req, true)}
	if partner, paired := s.renames.Partner(submitted.Repo); paired {
		pairedSubmission := submitted
		pairedSubmission.Repo = partner.String()
		keys = append(keys, reviewRequestKey(pairedSubmission, req, true))
	}
	rows, err := s.records.SubmittedReviewsByRequest(ctx, tx, submitted.Issue, keys)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, fmt.Errorf("%w: more than one receipt matches the stopped approval of %s#%d",
			errAmbiguousReview, submitted.Repo, submitted.Number)
	}
	row := rows[0]
	if row.Claim != submitted.Claim || row.Session != submitted.Session || row.Entry != submitted.Entry ||
		row.Number != submitted.Number || row.Head != submitted.Head || row.Event != submitted.Event ||
		!s.renames.Same(row.Repo, submitted.Repo) || row.Request != reviewRequestKey(row, req, true) {
		return nil, fmt.Errorf("%w: the stored receipt does not name the stopped approval of %s#%d",
			errAmbiguousReview, submitted.Repo, submitted.Number)
	}
	return &row, nil
}

func (s *server) sameReviewRepository(left, right string) bool {
	a, aErr := ghrepo.Parse("review repository", left)
	b, bErr := ghrepo.Parse("review repository", right)
	return aErr == nil && bErr == nil && strings.EqualFold(s.serving(a).String(), s.serving(b).String())
}
