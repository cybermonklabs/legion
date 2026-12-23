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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ReviewSubmitRequest is the body of `POST /legion/v1/reviews/submit`: the grant of the role that
// submits the review, its event (record.ReviewApprove, ReviewRequestChanges or ReviewComment), its
// body, required for every event but an approval, its inline findings, and an optional pull
// request. If none is named, the review is of the task's own pull request.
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
// recovery is refused. The transaction that applies the review to the workflow records its
// GitHub ID and completes its matching assignment (submissionRecorder). Returning a confirmed
// review for the same request also completes its matching assignment. A lock on each pull
// request prevents a submission from mistaking another request's in-flight create for its own.
// A supplied head must match the selected head. When the reviewer names a pull request, a
// matching active assignment supplies that head instead of the current own or linked head.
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
			"the pull request head moved from %s, which you read, to %s; nothing was posted or recorded. Read the new head and submit the review again",
			req.Head, target.HeadSHA))
		return
	}
	submitted := record.SubmittedReview{Issue: grant.Issue, Repo: target.Repo, Number: target.Number, Head: target.HeadSHA, Event: req.Event,
		Claim: grant.Claim, Session: c.Session, Entry: entry, RecordedAt: s.now().UTC()}
	submitted.Request = reviewRequestKey(submitted, req)
	defer s.reviewSubmissions.Lock(strings.ToLower(target.Repo) + ":" + fmt.Sprint(target.Number))()
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		submitted, err = s.records.StartSubmittedReview(ctx, tx, submitted)
		if assigned := target.assignment; err == nil && submitted.ReviewID != 0 && assigned != nil &&
			submitted.Entry == entry && submitted.Number == assigned.Number && submitted.Head == assigned.Head &&
			strings.EqualFold(submitted.Repo, assigned.Repo) {
			// An identical confirmed review fulfills this assignment, even if the architect
			// recorded it after the review. Delete only the assignment selected by this request.
			return s.records.CompleteReviewAssignment(ctx, tx, *assigned)
		}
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
	github, author, err := s.reviewClient(ctx, submitted)
	if err != nil {
		s.logRequestFailure(r, err, "api: prepare to post a review", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_WRITE_FAILED", "could not prepare the review App's GitHub client; nothing was posted")
		return
	}
	listed, err := githubrest.GetPages[githubReview](ctx, github, fmt.Sprintf("/pulls/%d/reviews", submitted.Number))
	if err != nil {
		s.logRequestFailure(r, err, "api: list the reviews before a submission", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_WRITE_FAILED", "could not list the pull request's reviews; nothing was posted by this call")
		return
	}
	review, err := s.postReview(ctx, &submitted, req, github, author, listed)
	if err != nil {
		s.logRequestFailure(r, err, "api: post a review as the review App", "issue", grant.Issue, "repo", submitted.Repo, "pullRequest", submitted.Number)
		if errors.Is(err, errAmbiguousReview) {
			s.writeFailure(w, r, http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS", fmt.Sprintf(
				"the review of %s#%d may already be posted, but its owner cannot be established: %v. This call posted or credited nothing new. Submit the same review again after a short wait, or inspect the pull request if multiple candidates remain",
				submitted.Repo, submitted.Number, err))
			return
		}
		s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_WRITE_FAILED", fmt.Sprintf(
			"could not confirm the review of %s#%d: %v; it may already be posted. Submit the same review again. A retry first checks for the earlier review",
			submitted.Repo, submitted.Number, err))
		return
	}
	submitted.ReviewID, submitted.SubmittedAt = review.ID, review.SubmittedAt
	fact := intake.PullRequestReview{Repo: submitted.Repo, Number: submitted.Number, ID: review.ID, SubmittedAt: review.SubmittedAt,
		State: githubReviewStates[submitted.Event], CommitID: review.CommitID, HeadSHA: submitted.Head, Author: review.User.Login, Body: review.Body,
		Submitted: &submitted}
	if _, err := s.apply(ctx, "api", "review-submitted:"+submitted.Request, fact,
		submissionRecorder{records: s.records, submitted: submitted, assignment: target.assignment}); err != nil {
		s.logRequestFailure(r, err, "api: apply a review the daemon submitted", "issue", grant.Issue, "review", review.ID)
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf(
			"GitHub took review %d, and the daemon could not record it; submit the same review again to recover the earlier review", review.ID))
		return
	}
	s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, ReviewSubmitResponse{ReviewID: review.ID, Head: submitted.Head})
}

// completedNamedReview recovers a confirmed submission after the assignment that selected its
// head is gone. When the request omits head, use the head of the caller's current launch.
func (s *server) completedNamedReview(ctx context.Context, req *ReviewSubmitRequest, c *supervise.Claim, entry int64, currentHead string) (ReviewSubmitResponse, error) {
	head := req.Head
	if head == "" && c.ReviewLaunchGeneration == c.Generation {
		head = c.ReviewLaunchHead
	}
	if head == currentHead || !reviewround.IsHead(head) {
		return ReviewSubmitResponse{}, nil
	}
	key := reviewRequestKey(record.SubmittedReview{Claim: c.Token, Entry: entry,
		Repo: req.PullRequest.Repo, Number: req.PullRequest.Number, Head: head}, *req)
	var id int64
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = s.records.CompletedSubmittedReviewID(ctx, tx, c.Issue, key)
		return err
	})
	return ReviewSubmitResponse{ReviewID: id, Head: head}, err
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
		Claim    claim.Token        `json:"claim"`
		Repo     string             `json:"repo"`
		Number   int                `json:"number"`
		Head     string             `json:"head"`
		Entry    int64              `json:"entry"`
		Event    record.ReviewEvent `json:"event"`
		Body     string             `json:"body"`
		Comments []ReviewComment    `json:"comments"`
	}{submitted.Claim, strings.ToLower(submitted.Repo), submitted.Number, submitted.Head, submitted.Entry, req.Event, req.Body, req.Comments})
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

// reviewTarget selects the task's own pull request when none is named. For a named pull request,
// the built-in reviewer's active assignment supplies the head in place of the own or linked
// record's head if both name that pull request. The own record must still permit a review.
// The target carries the matching assignment, if any, to complete with the confirmed review.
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
		case own.State != record.PullRequestOpen || !reviewround.IsHead(own.HeadSHA):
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
				if row != nil && row.Issue == issue.Key && row.State == record.PullRequestOpen && reviewround.IsHead(row.HeadSHA) {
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

// reviewClient is the review App's client and bot identity for the submitted repository.
func (s *server) reviewClient(ctx context.Context, submitted record.SubmittedReview) (githubrest.Client, string, error) {
	recorded, err := ghrepo.Parse("the repository of "+submitted.Issue+"'s reviewed pull request", submitted.Repo)
	if err != nil {
		return githubrest.Client{}, "", err
	}
	repository := s.serving(recorded)
	lease, err := s.tokens.Token(ctx, appauth.Review, repository.Owner())
	if err != nil {
		return githubrest.Client{}, "", fmt.Errorf("mint the review App token for %s: %w", repository, err)
	}
	if lease.Identity.Name == "" {
		return githubrest.Client{}, "", fmt.Errorf("the review App token for %s carries no bot identity", repository)
	}
	return githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}, lease.Identity.Name, nil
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
	github githubrest.Client, author string, listed []githubReview,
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
		comments, err := githubrest.GetPages[ReviewComment](ctx, github, fmt.Sprintf("%s/%d/comments", path, review.ID))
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
	if err := github.Post(ctx, path, githubReviewCreate{CommitID: submitted.Head, Event: githubReviewEvents[submitted.Event], Body: req.Body,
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

// submissionRecorder records GitHub's confirmed review and completes its matching assignment
// in the transaction that applies the review, ahead of the workflow.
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
