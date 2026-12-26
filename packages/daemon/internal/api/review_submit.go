package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type ReviewSubmitRequest struct {
	GrantID     string             `json:"grantId"`
	Head        string             `json:"head,omitempty"`
	Event       record.ReviewEvent `json:"event"`
	Body        string             `json:"body"`
	Comments    []ReviewComment    `json:"comments,omitempty"`
	PullRequest *ReviewPullRequest `json:"pullRequest,omitempty"`
}

type ReviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side,omitempty"`
	Body string `json:"body"`
}

type ReviewPullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

type ReviewSubmitResponse struct {
	ReviewID int64  `json:"reviewId"`
	Head     string `json:"head"`
}

const ReviewSubmitCaller = "review_submit"

var githubReviewEvents = map[record.ReviewEvent]string{
	record.ReviewApprove: "APPROVE", record.ReviewRequestChanges: "REQUEST_CHANGES", record.ReviewComment: "COMMENT",
}

var githubReviewStates = map[record.ReviewEvent]string{
	record.ReviewApprove: "approved", record.ReviewRequestChanges: "changes_requested", record.ReviewComment: "commented",
}

type githubReview struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type githubReviewCreate struct {
	CommitID string          `json:"commit_id"`
	Event    string          `json:"event"`
	Body     string          `json:"body,omitempty"`
	Comments []ReviewComment `json:"comments,omitempty"`
}

func (s *server) submitReview(w http.ResponseWriter, r *http.Request) {
	var req ReviewSubmitRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}) {
		return
	}
	if refusal := reviewRequestRefusal(req); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "REVIEW_ROLE_FORBIDDEN", "the controller's grant submits no review through the daemon; only the reviewer and a role whose step is of the type review do")
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return
	}
	ctx := githubrate.WithCaller(r.Context(), ReviewSubmitCaller)
	var c supervise.Claim
	position, err := s.handoffPosition(ctx, grant.Issue, grant.Role, grant.Claim, nil, &c, false)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the position of a review submission", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if position.issue == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	role := position.stepRole(grant.Role)
	if role != claim.RoleReviewer && plan.Type(position.run.Kept.Type) != plan.TypeReview {
		s.writeFailure(w, r, http.StatusForbidden, "REVIEW_ROLE_FORBIDDEN", fmt.Sprintf(
			"the %s of %s submits no review through the daemon: only the reviewer and a role whose step is of the type review do; nothing was posted", role, grant.Issue))
		return
	}
	target, refusal, err := s.reviewTarget(ctx, position, role, req.PullRequest)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the pull request a review is of", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the pull request the review is of")
		return
	}
	_, entry := c.ServingAt(position.issue.Generation, position.phase, role)
	if role == claim.RoleReviewer && req.PullRequest != nil &&
		(refusal == nil || refusal.Code == "REVIEW_PULL_REQUEST_NOT_ASSIGNED") {
		answer, err := s.completedNamedReview(ctx, &req, &c, entry, target.HeadSHA)
		if err != nil {
			s.logRequestFailure(r, err, "api: read the completed review submission", "issue", grant.Issue)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the completed review submission")
			return
		}
		if answer.ReviewID != 0 {
			s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, answer)
			return
		}
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.Head != "" && req.Head != target.HeadSHA {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_HEAD_MOVED", fmt.Sprintf(
			"the pull request head moved from %s, which you read, to %s; nothing was posted or recorded.",
			req.Head, target.HeadSHA))
		return
	}
	submitted := record.SubmittedReview{Issue: grant.Issue, Repo: target.Repo, Number: target.Number, Head: target.HeadSHA, Event: req.Event,
		Claim: grant.Claim, Session: c.Session, Entry: entry, RecordedAt: s.now().UTC()}
	answer, refusal, err := s.recordedReview(ctx, submitted, req, target.assignment, false)
	if err != nil {
		s.logRequestFailure(r, err, "api: submit a recorded review", "issue", grant.Issue, "repo", submitted.Repo, "pullRequest", submitted.Number)
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, answer)
}

type StoppedApprovalSubmitter interface {
	SubmitStoppedApproval(context.Context, string, claim.Token, string, ReviewSubmitRequest) (ReviewSubmitResponse, error)
	LookupStoppedApproval(context.Context, string, claim.Token, string, ReviewSubmitRequest, time.Time) (ReviewSubmitResponse, error)
}

func (h statingContract) SubmitStoppedApproval(ctx context.Context, issue string, token claim.Token, session string, req ReviewSubmitRequest) (ReviewSubmitResponse, error) {
	return h.reviews.submitStoppedApproval(ctx, issue, token, session, req)
}

func (s *server) submitStoppedApproval(ctx context.Context, issue string, token claim.Token, session string, req ReviewSubmitRequest) (ReviewSubmitResponse, error) {
	if s.pool == nil || s.records == nil || s.tokens == nil {
		return ReviewSubmitResponse{}, errors.New("the daemon's review submission service is unavailable")
	}
	if issue == "" || token == "" || session == "" || req.Event != record.ReviewApprove || !reviewround.IsHead(req.Head) || req.PullRequest == nil {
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
	answer, refusal, err := s.recordedReview(ctx, submitted, req, target.assignment, true)
	if err != nil {
		s.log.ErrorContext(ctx, "api: submit a stopped reviewer's approval", "issue", issue, "error", err)
	}
	if refusal != nil {
		return ReviewSubmitResponse{}, errors.New(refusal.Message)
	}
	return answer, nil
}

func (h statingContract) LookupStoppedApproval(ctx context.Context, issue string, token claim.Token, session string, req ReviewSubmitRequest, started time.Time) (ReviewSubmitResponse, error) {
	s := h.reviews
	if s.pool == nil || s.records == nil {
		return ReviewSubmitResponse{}, errors.New("the daemon's review submission record is unavailable")
	}
	if started.IsZero() || req.Event != record.ReviewApprove || !reviewround.IsHead(req.Head) || req.PullRequest == nil {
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

func (s *server) isStoppedReviewer(position completionPosition, c supervise.Claim, issue string, token claim.Token, session string) bool {
	return position.issue != nil && session != "" && c.Token == token && c.Project == s.project && c.Issue == issue &&
		c.Session == session && c.Gone() && !c.StepSuspended
}

func (s *server) committedStoppedApproval(ctx context.Context, c supervise.Claim, run record.Run, req ReviewSubmitRequest) (ReviewSubmitResponse, error) {
	if run.Role != claim.RoleReviewer || run.Claim != c.Token || run.Entry.Entry == 0 {
		return ReviewSubmitResponse{}, nil
	}
	var answer ReviewSubmitResponse
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := s.records.SubmittedReviewsOf(ctx, tx, []string{c.Issue})
		if err != nil {
			return err
		}
		for _, row := range rows[c.Issue] {
			if row.Claim == c.Token && row.Session == c.Session && row.Entry == run.Entry.Entry &&
				row.Event == req.Event && row.Head == req.Head && row.Number == req.PullRequest.Number &&
				s.sameReviewRepository(row.Repo, req.PullRequest.Repo) && row.Request == reviewRequestKey(row, req, true) {
				answer = ReviewSubmitResponse{ReviewID: row.ReviewID, Head: row.Head}
				break
			}
		}
		return nil
	})
	return answer, err
}

func (s *server) sameReviewRepository(left, right string) bool {
	a, aErr := ghrepo.Parse("review repository", left)
	b, bErr := ghrepo.Parse("review repository", right)
	return aErr == nil && bErr == nil && strings.EqualFold(s.serving(a).String(), s.serving(b).String())
}

func (s *server) recordedReview(ctx context.Context, submitted record.SubmittedReview, req ReviewSubmitRequest, assignment *record.ReviewAssignment, stopped bool) (ReviewSubmitResponse, *intake.Refusal, error) {
	fail := func(status int, code, message string, err error) (ReviewSubmitResponse, *intake.Refusal, error) {
		return ReviewSubmitResponse{}, &intake.Refusal{Status: status, Code: code, Message: message}, err
	}
	entry := submitted.Entry
	submitted.Request = reviewRequestKey(submitted, req, stopped)
	defer s.reviewSubmissions.Lock(strings.ToLower(submitted.Repo) + ":" + fmt.Sprint(submitted.Number))()
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		submitted, err = s.records.StartSubmittedReview(ctx, tx, submitted)
		if assigned := assignment; err == nil && submitted.ReviewID != 0 && assigned != nil &&
			submitted.Entry == entry && submitted.Number == assigned.Number && submitted.Head == assigned.Head &&
			strings.EqualFold(submitted.Repo, assigned.Repo) {
			return s.records.CompleteReviewAssignment(ctx, tx, *assigned)
		}
		return err
	}); err != nil {
		return fail(http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not record the review submission; nothing was posted, so send the same review again", err)
	}
	if submitted.ReviewID != 0 {
		return ReviewSubmitResponse{ReviewID: submitted.ReviewID, Head: submitted.Head}, nil, nil
	}
	read, write, author, err := s.reviewClients(ctx, submitted, stopped)
	if err != nil {
		message := "could not prepare the review App's GitHub client; nothing was posted"
		if stopped {
			message = "could not prepare the stopped reviewer's GitHub credentials; nothing was posted: " + err.Error()
		}
		return fail(http.StatusBadGateway, "GITHUB_WRITE_FAILED", message, err)
	}
	listed, err := githubrest.GetPages[githubReview](ctx, read, fmt.Sprintf("/pulls/%d/reviews", submitted.Number))
	if err != nil {
		return fail(http.StatusBadGateway, "GITHUB_WRITE_FAILED", "could not list the pull request's reviews; nothing was posted by this call", err)
	}
	review, err := s.postReview(ctx, &submitted, req, read, write, author, listed)
	if err != nil {
		if errors.Is(err, errAmbiguousReview) {
			return fail(http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS", fmt.Sprintf(
				"the review of %s#%d may already be posted, but its owner cannot be established: %v. This call posted or credited nothing new. Submit the same review again after a short wait, or inspect the pull request if multiple candidates remain",
				submitted.Repo, submitted.Number, err), err)
		}
		return fail(http.StatusBadGateway, "GITHUB_WRITE_FAILED", fmt.Sprintf(
			"could not confirm the review of %s#%d: %v; it may already be posted. Submit the same review again. A retry first checks for the earlier review",
			submitted.Repo, submitted.Number, err), err)
	}
	submitted.ReviewID, submitted.SubmittedAt = review.ID, review.SubmittedAt
	fact := intake.PullRequestReview{Repo: submitted.Repo, Number: submitted.Number, ID: review.ID, SubmittedAt: review.SubmittedAt,
		State: githubReviewStates[submitted.Event], CommitID: review.CommitID, HeadSHA: submitted.Head, Author: review.User.Login, Body: review.Body,
		Submitted: &submitted}
	if _, err := s.apply(ctx, "api", "review-submitted:"+submitted.Request, fact, submissionRecorder{records: s.records, submitted: submitted, assignment: assignment}); err != nil {
		return fail(http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf(
			"GitHub took review %d, and the daemon could not record it; submit the same review again to recover the earlier review", review.ID), err)
	}
	return ReviewSubmitResponse{ReviewID: review.ID, Head: submitted.Head}, nil, nil
}

func (s *server) completedNamedReview(ctx context.Context, req *ReviewSubmitRequest, c *supervise.Claim, entry int64, currentHead string) (ReviewSubmitResponse, error) {
	head := req.Head
	if head == "" && c.ReviewLaunchGeneration == c.Generation {
		head = c.ReviewLaunchHead
	}
	if head == currentHead || !commitid.Valid(head) {
		return ReviewSubmitResponse{}, nil
	}
	key := reviewRequestKey(record.SubmittedReview{Claim: c.Token, Entry: entry,
		Repo: req.PullRequest.Repo, Number: req.PullRequest.Number, Head: head}, *req, false)
	var id int64
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = s.records.CompletedSubmittedReviewID(ctx, tx, c.Issue, key)
		return err
	})
	return ReviewSubmitResponse{ReviewID: id, Head: head}, err
}

func reviewRequestRefusal(req ReviewSubmitRequest) *intake.Refusal {
	if _, known := githubReviewEvents[req.Event]; !known {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "REVIEW_EVENT_INVALID", Message: fmt.Sprintf(
			"event %q is none of %s, %s and %s; nothing was posted", req.Event, record.ReviewApprove, record.ReviewRequestChanges, record.ReviewComment)}
	}
	if req.Event != record.ReviewApprove && strings.TrimSpace(req.Body) == "" {
		return &intake.Refusal{Status: http.StatusBadRequest, Code: "REVIEW_BODY_REQUIRED", Message: fmt.Sprintf(
			"a review submitted with %s says why in its body; nothing was posted", req.Event)}
	}
	for at, comment := range req.Comments {
		if strings.TrimSpace(comment.Path) == "" || comment.Line < 1 || strings.TrimSpace(comment.Body) == "" ||
			comment.Side != "" && comment.Side != "LEFT" && comment.Side != "RIGHT" {
			return &intake.Refusal{Status: http.StatusBadRequest, Code: "REVIEW_COMMENT_INVALID", Message: fmt.Sprintf(
				"comment %d names no path, a line below 1, a side other than LEFT or RIGHT, or no body; nothing was posted", at+1)}
		}
	}
	return nil
}

func reviewRequestKey(submitted record.SubmittedReview, req ReviewSubmitRequest, stopped bool) string {
	var session string
	if stopped {
		session = submitted.Session
	}
	encoded, err := json.Marshal(struct {
		Claim    claim.Token        `json:"claim"`
		Repo     string             `json:"repo"`
		Number   int                `json:"number"`
		Head     string             `json:"head"`
		Entry    int64              `json:"entry"`
		Event    record.ReviewEvent `json:"event"`
		Body     string             `json:"body"`
		Comments []ReviewComment    `json:"comments"`
		Session  string             `json:"stoppedSession,omitempty"`
	}{submitted.Claim, strings.ToLower(submitted.Repo), submitted.Number, submitted.Head, submitted.Entry, req.Event, req.Body, req.Comments, session})
	if err != nil {
		panic(fmt.Sprintf("api: encode a review submission's key: %v", err))
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type reviewSubmissionTarget struct {
	record.PullRequest
	assignment *record.ReviewAssignment
}

func (s *server) reviewTarget(ctx context.Context, position completionPosition, role claim.Role, named *ReviewPullRequest) (reviewSubmissionTarget, *intake.Refusal, error) {
	issue := position.issue
	own := position.pullRequest
	if position.noStep {
		own = nil
	}
	var target *record.PullRequest
	if named == nil || own != nil && strings.EqualFold(own.Repo, named.Repo) && own.Number == named.Number {
		switch {
		case own == nil:
			return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_NO_PULL_REQUEST", Message: fmt.Sprintf(
				"the record holds no pull request of this claim's task of %s; nothing was posted", issue.Key)}, nil
		case own.State != record.PullRequestOpen || !commitid.Valid(own.HeadSHA):
			return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_NO_PULL_REQUEST", Message: fmt.Sprintf(
				"the record holds pull request %s#%d of %s %s at head %q, and only an open pull request at a full head takes a review; nothing was posted",
				own.Repo, own.Number, issue.Key, own.State, own.HeadSHA)}, nil
		}
		if role != claim.RoleReviewer {
			return reviewSubmissionTarget{PullRequest: *own}, nil, nil
		}
		target = own
	}
	var completing *record.ReviewAssignment
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		if target == nil && worksLinks(position) {
			link, err := s.records.PullRequestLinkOf(ctx, tx, named.Repo, named.Number)
			if err != nil {
				return err
			}
			if link != nil && link.Issue == issue.Key && !link.Refused.OutOfSet() {
				row, err := s.records.PullRequestRowByNumber(ctx, tx, named.Repo, named.Number)
				if err != nil {
					return err
				}
				if row != nil && row.Issue == issue.Key && row.State == record.PullRequestOpen && commitid.Valid(row.HeadSHA) {
					target = row
				}
			}
		}
		var assigned *record.ReviewAssignment
		var err error
		switch {
		case target == nil:
			assigned, err = s.records.ReviewAssignmentOf(ctx, tx, issue.Key)
		case role == claim.RoleReviewer:
			assigned, err = record.ActiveReviewAssignment(ctx, s.records, tx, issue.Key)
		}
		if named == nil {
			if assigned != nil && assigned.Number == own.Number && strings.EqualFold(assigned.Repo, own.Repo) && assigned.Head == own.HeadSHA {
				completing = assigned
			}
			return err
		}
		if err != nil || assigned == nil || assigned.Number != named.Number || !strings.EqualFold(assigned.Repo, named.Repo) {
			return err
		}
		pr := assigned.PullRequest()
		target = &pr
		if role == claim.RoleReviewer {
			completing = assigned
		}
		return nil
	})
	if err != nil {
		return reviewSubmissionTarget{}, nil, err
	}
	if target != nil {
		return reviewSubmissionTarget{PullRequest: *target, assignment: completing}, nil, nil
	}
	return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_PULL_REQUEST_NOT_ASSIGNED", Message: fmt.Sprintf(
		"%s#%d is neither the pull request of this claim's task of %s, an open pull request the issue links that the task works, nor the pull request a review assignment of the issue records; nothing was posted",
		named.Repo, named.Number, issue.Key)}, nil
}

func worksLinks(position completionPosition) bool {
	if position.plan == nil {
		return true
	}
	merging, _ := position.plan.MergingTask()
	return position.task == merging
}

func (s *server) reviewClients(ctx context.Context, submitted record.SubmittedReview, stopped bool) (read, write githubrest.Client, author string, err error) {
	recorded, err := ghrepo.Parse("the repository of "+submitted.Issue+"'s reviewed pull request", submitted.Repo)
	if err != nil {
		return read, write, "", err
	}
	repository := s.serving(recorded)
	api := githubrest.RepositoryAPI(s.githubAPI, repository)
	var lease appauth.Lease
	if stopped {
		scoped, ok := s.tokens.(appauth.RepositoryWriteTokens)
		if !ok {
			return read, write, "", errors.New("no repository-scoped GitHub write credential is configured")
		}
		lease, err = scoped.RepositoryWriteToken(ctx, appauth.Review, repository)
		if err != nil {
			return read, write, "", fmt.Errorf("get the claim's repository-scoped GitHub write credential: %w", err)
		}
		if lease.Token == "" {
			return read, write, "", errors.New("the claim's repository-scoped GitHub write credential is empty")
		}
		readLease, err := s.tokens.ReadToken(ctx, appauth.Review, repository.Owner())
		if err != nil {
			return read, write, "", fmt.Errorf("get the review App's read-only GitHub credential: %w", err)
		}
		if readLease.Token == "" {
			return read, write, "", errors.New("the review App's read-only GitHub credential is empty")
		}
		read = githubrest.Client{Token: readLease.Token, API: api}
	} else {
		lease, err = s.tokens.Token(ctx, appauth.Review, repository.Owner())
		if err != nil {
			return read, write, "", fmt.Errorf("mint the review App token for %s: %w", repository, err)
		}
		read = githubrest.Client{Token: lease.Token, API: api}
	}
	if lease.Identity.Name == "" {
		return read, write, "", fmt.Errorf("the review App token for %s carries no bot identity", repository)
	}
	return read, githubrest.Client{Token: lease.Token, API: api}, lease.Identity.Name, nil
}

var errAmbiguousReview = errors.New("ambiguous review submission")

const reviewRetryWait = 2 * time.Minute

func (s *server) postReview(ctx context.Context, submitted *record.SubmittedReview, req ReviewSubmitRequest,
	read, write githubrest.Client, author string, listed []githubReview,
) (githubReview, error) {
	if submitted.AttemptedAt != nil && submitted.Before == nil {
		return githubReview{}, fmt.Errorf("%w: the submission has no pre-create review list", errAmbiguousReview)
	}
	before := make(map[int64]struct{}, len(submitted.Before))
	for _, id := range submitted.Before {
		before[id] = struct{}{}
	}
	path := fmt.Sprintf("/pulls/%d/reviews", submitted.Number)
	var recovered githubReview
	for _, review := range listed {
		if _, existed := before[review.ID]; submitted.AttemptedAt == nil || existed || !matches(review, submitted, req, author) {
			continue
		}
		var other *record.SubmittedReview
		if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			other, err = s.records.SubmittedReviewOf(ctx, tx, submitted.Repo, review.ID)
			return err
		}); err != nil {
			return githubReview{}, fmt.Errorf("read whether review %d of %s#%d is recorded: %w", review.ID, submitted.Repo, submitted.Number, err)
		}
		if other != nil {
			continue
		}
		comments, err := githubrest.GetPages[ReviewComment](ctx, read, fmt.Sprintf("%s/%d/comments", path, review.ID))
		if err != nil {
			return githubReview{}, fmt.Errorf("read the inline findings of review %d: %w", review.ID, err)
		}
		if !sameReviewComments(comments, req.Comments) {
			return githubReview{}, fmt.Errorf("%w: review %d has different inline findings", errAmbiguousReview, review.ID)
		}
		if recovered.ID != 0 {
			return githubReview{}, fmt.Errorf("%w: reviews %d and %d both match the request", errAmbiguousReview, recovered.ID, review.ID)
		}
		recovered = review
	}
	if recovered.ID != 0 {
		return recovered, nil
	}
	now := s.now().UTC()
	if submitted.AttemptedAt != nil && now.Sub(*submitted.AttemptedAt) < reviewRetryWait {
		return githubReview{}, fmt.Errorf("%w: the prior create has no visible matching review yet and its two-minute retry wait has not ended", errAmbiguousReview)
	}
	submitted.Before = make([]int64, len(listed))
	for at, review := range listed {
		submitted.Before[at] = review.ID
	}
	submitted.AttemptedAt = &now
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.SetSubmittedReviewAttempt(ctx, tx, *submitted)
	}); err != nil {
		return githubReview{}, err
	}
	var review githubReview
	if err := write.Post(ctx, path, githubReviewCreate{CommitID: submitted.Head, Event: githubReviewEvents[submitted.Event], Body: req.Body,
		Comments: req.Comments}, &review); err != nil {
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status >= 400 && answer.Status < 500 {
			submitted.AttemptedAt = nil
			if clearErr := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
				return s.records.SetSubmittedReviewAttempt(ctx, tx, *submitted)
			}); clearErr != nil {
				return githubReview{}, errors.Join(err, clearErr)
			}
		}
		return githubReview{}, err
	}
	if !matches(review, submitted, req, author) {
		return githubReview{}, fmt.Errorf("GitHub answered the review of %s#%d with a missing id or different author, head, event or body", submitted.Repo, submitted.Number)
	}
	return review, nil
}

func matches(review githubReview, submitted *record.SubmittedReview, req ReviewSubmitRequest, author string) bool {
	return review.ID != 0 && strings.EqualFold(review.User.Login, author) && review.CommitID == submitted.Head &&
		strings.EqualFold(review.State, githubReviewStates[submitted.Event]) && review.Body == req.Body
}

func sameReviewComments(got, want []ReviewComment) bool {
	if len(got) != len(want) {
		return false
	}
	normalize := func(comment ReviewComment) ReviewComment {
		if comment.Side == "" {
			comment.Side = "RIGHT"
		}
		return comment
	}
	counts := make(map[ReviewComment]int, len(want))
	for _, comment := range want {
		counts[normalize(comment)]++
	}
	for _, comment := range got {
		comment = normalize(comment)
		if counts[comment] == 0 {
			return false
		}
		counts[comment]--
	}
	return true
}

type submissionRecorder struct {
	records    record.Store
	submitted  record.SubmittedReview
	assignment *record.ReviewAssignment
}

func (h submissionRecorder) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	if err := h.records.PutSubmittedReview(ctx, tx, h.submitted); err != nil || h.assignment == nil {
		return intake.Result{}, err
	}
	return intake.Result{}, h.records.CompleteReviewAssignment(ctx, tx, *h.assignment)
}
