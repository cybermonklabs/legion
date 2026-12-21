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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ReviewSubmitRequest is the body of `POST /legion/v1/reviews/submit`: the grant of the role that
// submits the review, its event (record.ReviewApprove, ReviewRequestChanges or ReviewComment), its
// body, required for every event but an approval, its inline findings, and the pull request it is
// of, where it is not the grant's task's own.
type ReviewSubmitRequest struct {
	GrantID     string             `json:"grantId"`
	Head        string             `json:"head,omitempty"`
	Event       record.ReviewEvent `json:"event"`
	Body        string             `json:"body"`
	Comments    []ReviewComment    `json:"comments,omitempty"`
	PullRequest *ReviewPullRequest `json:"pullRequest,omitempty"`
}

// ReviewComment is one inline finding of a submitted review, passed to GitHub's create of the
// review as one of its comments: the file, the line of the diff, its side (LEFT or RIGHT, GitHub's
// RIGHT where it names none) and what it says.
type ReviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side,omitempty"`
	Body string `json:"body"`
}

// ReviewPullRequest names the pull request a submitted review is of, by its repository
// (`owner/name`) and number.
type ReviewPullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// ReviewSubmitResponse is the review GitHub took: its id and the head the daemon posted it at.
type ReviewSubmitResponse struct {
	ReviewID int64  `json:"reviewId"`
	Head     string `json:"head"`
}

// reviewSubmitCaller is the caller kind of the review submission's GitHub calls
// (githubrate.WithCaller).
const reviewSubmitCaller = "review_submit"

// githubReviewEvents is the event GitHub's create of a review takes for each event the route takes.
var githubReviewEvents = map[record.ReviewEvent]string{
	record.ReviewApprove: "APPROVE", record.ReviewRequestChanges: "REQUEST_CHANGES", record.ReviewComment: "COMMENT",
}

// githubReviewStates is the state GitHub gives a review submitted with each event.
var githubReviewStates = map[record.ReviewEvent]string{
	record.ReviewApprove: "approved", record.ReviewRequestChanges: "changes_requested", record.ReviewComment: "commented",
}

// githubReview is a review as GitHub answers its create and lists a pull request's reviews.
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

// githubReviewCreate is the body of GitHub's create of a review
// (`POST /repos/{owner}/{repo}/pulls/{number}/reviews`).
type githubReviewCreate struct {
	CommitID string          `json:"commit_id"`
	Event    string          `json:"event"`
	Body     string          `json:"body,omitempty"`
	Comments []ReviewComment `json:"comments,omitempty"`
}

// submitReview is the review submission route. The daemon posts the review as the review App on
// the pull request of the grant's task, or the one the request names that the issue links and the
// task works, or the one a review assignment of the issue records, at the head the record holds for
// it, and records whose review it is: the claim, the session that claim registered, the head and
// the entry the claim served (record.SubmittedReview). That record, not the review's body, is what
// the workflow reads to say whether a review-App review is the reviewer's own (workflow's
// byReviewer).
//
// The submission and the IDs listed before its first create are recorded before GitHub is asked
// to create it, under a key the same request makes again (reviewRequestKey). A retry excludes
// those earlier reviews and recovers only one exact, unowned review by the review App; ambiguous
// recovery is refused. GitHub's review ID is written in the transaction that applies the review
// to the workflow (submissionRecorder). Submissions on one pull request share a lock, so another
// request cannot mistake an in-flight create for its own. A supplied Head must still match the
// record, so a push during a reviewer's turn cannot credit its approval to unread code.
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
	ctx := githubrate.WithCaller(r.Context(), reviewSubmitCaller)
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
	target, refusal, err := s.reviewTarget(ctx, position, req.PullRequest)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the pull request a review is of", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the pull request the review is of")
		return
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.Head != "" && req.Head != target.HeadSHA {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_HEAD_MOVED", fmt.Sprintf(
			"the pull request head moved from %s, which you read, to %s; nothing was posted or recorded. Read the new head and submit the review again",
			req.Head, target.HeadSHA))
		return
	}
	_, entry := c.ServingAt(position.issue.Generation, position.phase, role)
	submitted := record.SubmittedReview{Issue: grant.Issue, Repo: target.Repo, Number: target.Number, Head: target.HeadSHA, Event: req.Event,
		Claim: grant.Claim, Session: c.Session, Entry: entry, RecordedAt: s.now().UTC()}
	answer, refusal, err := s.recordedReview(ctx, submitted, req, false)
	if err != nil {
		s.logRequestFailure(r, err, "api: submit a recorded review", "issue", grant.Issue, "repo", submitted.Repo, "pullRequest", submitted.Number)
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, answer)
}

// StoppedApprovalSubmitter is used only in process by the answer tool, after its head and leak checks.
// The issue, claim and session come from the recorded conversation, not the tool arguments.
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
	ctx = githubrate.WithCaller(ctx, reviewSubmitCaller)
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
	target, refusal, err := s.reviewTarget(ctx, position, nil)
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
	answer, refusal, err := s.recordedReview(ctx, submitted, req, true)
	if err != nil {
		s.log.ErrorContext(ctx, "api: submit a stopped reviewer's approval", "issue", issue, "error", err)
	}
	if refusal != nil {
		return ReviewSubmitResponse{}, errors.New(refusal.Message)
	}
	return answer, nil
}

// LookupStoppedApproval is read-only. The answer loop calls it before taking its write gate.
// A GitHub review that has not been committed by the daemon is not a positive result.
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

// recordedReview owns the create/recovery lock and records provenance in the workflow's transaction.
// A stopped answer uses only a repository-scoped write lease, and a separate read-only lease.
func (s *server) recordedReview(ctx context.Context, submitted record.SubmittedReview, req ReviewSubmitRequest, stopped bool) (ReviewSubmitResponse, *intake.Refusal, error) {
	fail := func(status int, code, message string, err error) (ReviewSubmitResponse, *intake.Refusal, error) {
		return ReviewSubmitResponse{}, &intake.Refusal{Status: status, Code: code, Message: message}, err
	}
	submitted.Request = reviewRequestKey(submitted, req, stopped)
	defer s.reviewSubmissions.Lock(strings.ToLower(submitted.Repo) + ":" + fmt.Sprint(submitted.Number))()
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		submitted, err = s.records.StartSubmittedReview(ctx, tx, submitted)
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
	if _, err := s.apply(ctx, "api", "review-submitted:"+submitted.Request, fact, submissionRecorder{records: s.records, submitted: submitted}); err != nil {
		return fail(http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf(
			"GitHub took review %d, and the daemon could not record it; submit the same review again to recover the earlier review", review.ID), err)
	}
	return ReviewSubmitResponse{ReviewID: review.ID, Head: submitted.Head}, nil, nil
}

// reviewRequestRefusal is the refusal of a request whose event, body or inline findings no review
// can be submitted with, nil for one that can. It reads nothing, so it comes before the grant.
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

// reviewRequestKey is the key of a submission, the lower-case hex SHA-256 of everything that
// makes it the review it is: the claim, the pull request, the head, the entry the claim served,
// and the event, body and inline findings the role sent. The same request sent again makes the
// same key, whichever grant it redeems; a review the role changed makes another.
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

// reviewTarget is the pull request a review submitted from position is of, at the head the record
// holds for it: the task's own where named is nil or names it; else one the issue links, open,
// where the task works the issue's links (the task that merges, or the one task of a run with no
// plan rows); else the side pull request a review assignment of the issue records, at the assigned
// head (assignedReview). Any other is refused REVIEW_PULL_REQUEST_NOT_ASSIGNED, and a task's own
// that is missing, not open or at no full head REVIEW_NO_PULL_REQUEST.
func (s *server) reviewTarget(ctx context.Context, position completionPosition, named *ReviewPullRequest) (record.PullRequest, *intake.Refusal, error) {
	issue := position.issue
	own := position.pullRequest
	if position.noStep {
		own = nil
	}
	if named == nil || own != nil && strings.EqualFold(own.Repo, named.Repo) && own.Number == named.Number {
		switch {
		case own == nil:
			return record.PullRequest{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_NO_PULL_REQUEST", Message: fmt.Sprintf(
				"the record holds no pull request of this claim's task of %s; nothing was posted", issue.Key)}, nil
		case own.State != record.PullRequestOpen || !reviewround.IsHead(own.HeadSHA):
			return record.PullRequest{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_NO_PULL_REQUEST", Message: fmt.Sprintf(
				"the record holds pull request %s#%d of %s %s at head %q, and only an open pull request at a full head takes a review; nothing was posted",
				own.Repo, own.Number, issue.Key, own.State, own.HeadSHA)}, nil
		}
		return *own, nil, nil
	}
	var target *record.PullRequest
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if worksLinks(position) {
			link, err := s.records.PullRequestLinkOf(ctx, tx, named.Repo, named.Number)
			if err != nil {
				return err
			}
			if link != nil && link.Issue == issue.Key && !link.Refused.OutOfSet() {
				row, err := s.records.PullRequestRowByNumber(ctx, tx, named.Repo, named.Number)
				if err != nil {
					return err
				}
				if row != nil && row.Issue == issue.Key && row.State == record.PullRequestOpen && reviewround.IsHead(row.HeadSHA) {
					target = row
					return nil
				}
			}
		}
		assigned, err := s.assignedReview(ctx, tx, issue.Key, named.Repo, named.Number)
		if err != nil || assigned == nil {
			return err
		}
		target = assigned
		return nil
	})
	if err != nil {
		return record.PullRequest{}, nil, err
	}
	if target != nil {
		return *target, nil, nil
	}
	return record.PullRequest{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_PULL_REQUEST_NOT_ASSIGNED", Message: fmt.Sprintf(
		"%s#%d is neither the pull request of this claim's task of %s, an open pull request the issue links that the task works, nor the pull request a review assignment of the issue records; nothing was posted",
		named.Repo, named.Number, issue.Key)}, nil
}

// worksLinks says whether position's task works the pull requests its issue links, as the
// workflow's round of that task judges them (workflow's worksLinks): the task that merges, and the
// one task of a run with no plan rows.
func worksLinks(position completionPosition) bool {
	if position.plan == nil {
		return true
	}
	merging, _ := position.plan.MergingTask()
	return position.task == merging
}

// assignedReview is the pull request a review assignment of issue records, at the assigned head,
// where it is pull request number of repo, its repository compared without case as GitHub compares
// names (record.ReviewAssignmentOf); nil for any other. It names the repository as the assignment
// does, which is the spelling the route reads the pull request's reviews under.
func (s *server) assignedReview(ctx context.Context, tx pgx.Tx, issue, repo string, number int) (*record.PullRequest, error) {
	assigned, err := s.records.ReviewAssignmentOf(ctx, tx, issue)
	if err != nil || assigned == nil || !strings.EqualFold(assigned.Repo, repo) || assigned.Number != number {
		return nil, err
	}
	target := assigned.PullRequest()
	return &target, nil
}

// reviewClients keeps the live route's credential and separates stopped-answer reads from writes.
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

// reviewRetryWait is a best-effort policy, not proof that a write failed. After two minutes a
// retry lists reviews again and may create one if none matches. A write invisible beyond this
// bound can leave an extra review, which has no submission record and decides no round.
const reviewRetryWait = 2 * time.Minute

// postReview recovers only a single exact review created after the persisted pre-create list.
// Reviews already present, by another author, at another head, or owned by another submission
// cannot be this request's lost create. Inline findings must match too, not just the body.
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

// matches says whether review is the one submitted asks for: it has an id, author wrote it at
// submitted's head, in the state of submitted's event, with req's body. postReview recovers a lost
// create and checks GitHub's answer to a create by this one test.
func matches(review githubReview, submitted *record.SubmittedReview, req ReviewSubmitRequest, author string) bool {
	return review.ID != 0 && strings.EqualFold(review.User.Login, author) && review.CommitID == submitted.Head &&
		strings.EqualFold(review.State, githubReviewStates[submitted.Event]) && review.Body == req.Body
}

// sameReviewComments compares findings without depending on GitHub's list order. An omitted side
// means RIGHT in a create, and repeated identical findings still have to match in number.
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

// submissionRecorder writes the review GitHub took onto its submission's record
// (record.Store.PutSubmittedReview), ahead of the workflow, in the transaction that applies the
// review (submitReview), so the record and the judgement of the review commit together.
type submissionRecorder struct {
	records   record.Store
	submitted record.SubmittedReview
}

func (h submissionRecorder) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, h.records.PutSubmittedReview(ctx, tx, h.submitted)
}
