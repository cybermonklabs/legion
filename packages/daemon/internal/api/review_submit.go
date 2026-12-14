package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	Event       string             `json:"event"`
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
var githubReviewEvents = map[string]string{
	record.ReviewApprove: "APPROVE", record.ReviewRequestChanges: "REQUEST_CHANGES", record.ReviewComment: "COMMENT",
}

// githubReviewStates is the state GitHub gives a review submitted with each event.
var githubReviewStates = map[string]string{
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
// The submission is recorded before GitHub is asked, under a key that the same request makes
// again (reviewRequestKey), and a retry answers from it: where the record holds GitHub's review
// id, the retry answers that review; where it holds none, the retry looks for the review among the
// pull request's reviews before it posts one, so a reply lost on either side posts no second
// review. GitHub's review id is written on the record in the transaction that applies the review
// to the workflow (submissionRecorder), so a review is judged with its record once, and its
// webhook, delivered before or after, judges nothing with it (workflow's judgedWhenSubmitted).
// Submissions of one request take a lock of their own, since a retry sent while the first is still
// asking GitHub would find no review to answer and post one.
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
	position, err := s.handoffPosition(ctx, grant.Issue, grant.Role, grant.Claim, nil, &c)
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
	_, entry := c.ServingAt(position.issue.Generation, position.phase, role)
	submitted := record.SubmittedReview{Issue: grant.Issue, Repo: target.Repo, Number: target.Number, Head: target.HeadSHA, Event: req.Event,
		Claim: grant.Claim, Session: c.Session, Entry: entry, RecordedAt: s.now().UTC()}
	submitted.Request = reviewRequestKey(submitted, req)
	defer s.reviewSubmissions.Lock(submitted.Request)()
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		submitted, err = s.records.StartSubmittedReview(ctx, tx, submitted)
		return err
	}); err != nil {
		s.logRequestFailure(r, err, "api: record a review submission", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not record the review submission; nothing was posted, so send the same review again")
		return
	}
	if submitted.ReviewID != 0 {
		s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, ReviewSubmitResponse{ReviewID: submitted.ReviewID, Head: submitted.Head})
		return
	}
	review, err := s.postReview(ctx, submitted, req)
	if err != nil {
		s.logRequestFailure(r, err, "api: post a review as the review App", "issue", grant.Issue, "repo", submitted.Repo, "pullRequest", submitted.Number)
		s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_WRITE_FAILED", fmt.Sprintf(
			"GitHub did not take the review of %s#%d: %v; send the same review again, which posts no second review", submitted.Repo, submitted.Number, err))
		return
	}
	submitted.ReviewID, submitted.SubmittedAt = review.ID, review.SubmittedAt
	fact := intake.PullRequestReview{Repo: submitted.Repo, Number: submitted.Number, ID: review.ID, SubmittedAt: review.SubmittedAt,
		State: githubReviewStates[submitted.Event], CommitID: review.CommitID, HeadSHA: submitted.Head, Author: review.User.Login, Body: review.Body,
		Submitted: &submitted}
	if _, err := s.apply(ctx, "api", "review-submitted:"+submitted.Request, fact, submissionRecorder{records: s.records, submitted: submitted}); err != nil {
		s.logRequestFailure(r, err, "api: apply a review the daemon submitted", "issue", grant.Issue, "review", review.ID)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf(
			"GitHub took review %d, and the daemon could not record it; send the same review again, which posts no second review", review.ID))
		return
	}
	s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, ReviewSubmitResponse{ReviewID: review.ID, Head: submitted.Head})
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
func reviewRequestKey(submitted record.SubmittedReview, req ReviewSubmitRequest) string {
	encoded, err := json.Marshal(struct {
		Claim    claim.Token     `json:"claim"`
		Repo     string          `json:"repo"`
		Number   int             `json:"number"`
		Head     string          `json:"head"`
		Entry    int64           `json:"entry"`
		Event    string          `json:"event"`
		Body     string          `json:"body"`
		Comments []ReviewComment `json:"comments"`
	}{submitted.Claim, strings.ToLower(submitted.Repo), submitted.Number, submitted.Head, submitted.Entry, req.Event, req.Body, req.Comments})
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
	if err != nil || target != nil {
		if target == nil {
			return record.PullRequest{}, nil, err
		}
		return *target, nil, err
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

// postReview is the review GitHub holds for submitted: the one an earlier submission of the same
// request posted, found among the pull request's reviews, where GitHub took it and its answer was
// lost (a review of the event's state and the request's body, submitted no earlier than a minute
// before the submission was recorded, that no other submission recorded), else the one GitHub
// answers this create with. Both are asked as the review App, minted for the repository GitHub
// holds the recorded one under now (serving).
func (s *server) postReview(ctx context.Context, submitted record.SubmittedReview, req ReviewSubmitRequest) (githubReview, error) {
	recorded, err := ghrepo.Parse("the repository of "+submitted.Issue+"'s reviewed pull request", submitted.Repo)
	if err != nil {
		return githubReview{}, err
	}
	repository := s.serving(recorded)
	lease, err := s.tokens.Token(ctx, appauth.Review, repository.Owner())
	if err != nil {
		return githubReview{}, fmt.Errorf("mint the review App token for %s: %w", repository, err)
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}
	path := fmt.Sprintf("/pulls/%d/reviews", submitted.Number)
	listed, err := githubrest.GetPages[githubReview](ctx, github, path)
	if err != nil {
		return githubReview{}, fmt.Errorf("list the reviews of %s#%d: %w", repository, submitted.Number, err)
	}
	for _, review := range listed {
		if !strings.EqualFold(review.State, githubReviewStates[submitted.Event]) || review.Body != req.Body ||
			review.SubmittedAt.Before(submitted.RecordedAt.Add(-time.Minute)) {
			continue
		}
		var other *record.SubmittedReview
		if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			other, err = s.records.SubmittedReviewOf(ctx, tx, submitted.Repo, review.ID)
			return err
		}); err != nil {
			return githubReview{}, fmt.Errorf("read whether review %d of %s#%d is recorded: %w", review.ID, repository, submitted.Number, err)
		}
		if other == nil {
			return review, nil
		}
	}
	var review githubReview
	if err := github.Post(ctx, path, githubReviewCreate{CommitID: submitted.Head, Event: githubReviewEvents[submitted.Event], Body: req.Body,
		Comments: req.Comments}, &review); err != nil {
		return githubReview{}, err
	}
	if review.ID == 0 {
		return githubReview{}, fmt.Errorf("GitHub answered the review of %s#%d with no id", repository, submitted.Number)
	}
	return review, nil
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
