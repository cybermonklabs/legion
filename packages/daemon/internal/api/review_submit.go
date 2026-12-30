package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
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
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	asked := s.now().UTC()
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
		sameOpenEntry := entry > 0 && position.run.Mark == record.RunOpen && position.run.Claim == c.Token &&
			position.run.Ref.Generation() == position.issue.Generation && position.run.Entry.Entry == entry
		answer, err := s.completedNamedReview(ctx, &req, &c, entry, target.HeadSHA, sameOpenEntry)
		if err != nil {
			if errors.Is(err, errAmbiguousReview) {
				s.writeFailure(w, r, http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS", err.Error())
				return
			}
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
	if req.Head == "" && target.assignedBeforeMerge != "" {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_HEAD_MOVED", fmt.Sprintf(
			"your review assignment names head %s, and the pull request merged at head %s; nothing was posted or recorded. "+
				"Read %s and submit the review again, naming the pull request and that head.",
			target.assignedBeforeMerge, target.HeadSHA, target.HeadSHA))
		return
	}
	submitted := record.SubmittedReview{Issue: grant.Issue, Repo: target.Repo, Number: target.Number, Head: target.HeadSHA, Event: req.Event,
		Claim: grant.Claim, Session: c.Session, Entry: entry, RecordedAt: asked}
	answer, refusal, err := s.recordedReview(ctx, submitted, req, false, target.assignment)
	if err != nil {
		var text *reviewTextFailure
		if errors.As(err, &text) {
			s.logRequestFailure(r, text.err, "api: check review text", "issue", grant.Issue, "repo", submitted.Repo, "pullRequest", submitted.Number, "field", text.field)
		} else {
			s.logRequestFailure(r, err, "api: submit a review", "issue", grant.Issue, "repo", submitted.Repo, "pullRequest", submitted.Number)
		}
	}
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	s.writeAnswer(w, r, AnswerReviewSubmit, http.StatusOK, answer)
}

func (s *server) completedNamedReview(ctx context.Context, req *ReviewSubmitRequest, c *supervise.Claim, entry int64, currentHead string, sameOpenEntry bool) (ReviewSubmitResponse, error) {
	if req.Head == "" && currentHead == "" {
		session := c.Session
		if sameOpenEntry {
			session = ""
		}
		var answer ReviewSubmitResponse
		err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			reviews, err := s.records.CompletedReviewsForPull(ctx, tx, record.SubmittedReview{
				Issue: c.Issue, Claim: c.Token, Session: session, Entry: entry,
				Repo: req.PullRequest.Repo, Number: req.PullRequest.Number, Event: req.Event,
			})
			if err != nil {
				return err
			}
			for _, review := range reviews {
				if reviewRequestKey(review, *req, false) != review.Request {
					continue
				}
				if answer.ReviewID != 0 {
					return fmt.Errorf("%w: name the reviewed commit to distinguish the earlier submissions", errAmbiguousReview)
				}
				answer = ReviewSubmitResponse{ReviewID: review.ReviewID, Head: review.Head}
			}
			return nil
		})
		return answer, err
	}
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

// recordedReview records a review submission, posts it and records what GitHub took. A live
// submission and a stopped reviewer's approval share it, so both take the same idempotency
// record, the same repository lock and the same recovery of an earlier review. It writes no
// HTTP response: a refusal is the caller's to render.
func (s *server) recordedReview(ctx context.Context, submitted record.SubmittedReview, req ReviewSubmitRequest,
	stopped bool, assignment *record.ReviewAssignment) (ReviewSubmitResponse, *intake.Refusal, error) {
	fail := func(status int, code, message string, err error) (ReviewSubmitResponse, *intake.Refusal, error) {
		return ReviewSubmitResponse{}, &intake.Refusal{Status: status, Code: code, Message: message}, err
	}
	entry := submitted.Entry
	submitted.Request = reviewRequestKey(submitted, req, stopped)
	targetRepo := submitted.Repo
	lockRepo := strings.ToLower(targetRepo)
	if partner, paired := s.renames.Partner(targetRepo); paired {
		lockRepo = min(lockRepo, strings.ToLower(partner.String()))
	}
	defer s.reviewSubmissions.Lock(lockRepo + ":" + strconv.Itoa(submitted.Number))()
	if err := store.TransactScoped(ctx, s.pool, "start a review submission", treelock.ForIssues(submitted.Issue), func(ctx context.Context, tx pgx.Tx) error {
		if stopped {
			earlier, err := s.stoppedReviewReceipt(ctx, tx, submitted, req)
			if err != nil {
				return err
			}
			if earlier != nil {
				submitted = *earlier
			}
		}
		var err error
		submitted, err = s.records.StartSubmittedReview(ctx, tx, submitted)
		if assigned := assignment; err == nil && submitted.ReviewID != 0 && assigned != nil &&
			submitted.Entry == entry && submitted.Number == assigned.Number && submitted.Head == assigned.Head &&
			strings.EqualFold(targetRepo, assigned.Repo) {
			return s.records.CompleteReviewAssignment(ctx, tx, *assigned)
		}
		return err
	}); err != nil {
		if errors.Is(err, errAmbiguousReview) {
			return fail(http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS", err.Error(), err)
		}
		logged := fmt.Errorf("api: record a review submission: %w", err)
		return fail(http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not record the review submission; nothing was posted, so send the same review again", logged)
	}
	if submitted.ReviewID != 0 {
		return ReviewSubmitResponse{ReviewID: submitted.ReviewID, Head: submitted.Head}, nil, nil
	}
	read, write, author, err := s.reviewClients(ctx, submitted.Issue, targetRepo, stopped)
	if err != nil {
		logged := fmt.Errorf("api: prepare to post a review: %w", err)
		return fail(http.StatusBadGateway, "GITHUB_WRITE_FAILED", "could not prepare the review App's GitHub client; nothing was posted", logged)
	}
	listed, err := githubrest.GetPages[githubReview](ctx, read, fmt.Sprintf("/pulls/%d/reviews", submitted.Number))
	if err != nil {
		logged := fmt.Errorf("api: list the reviews before a submission: %w", err)
		return fail(http.StatusBadGateway, "GITHUB_WRITE_FAILED", "could not list the pull request's reviews; nothing was posted by this call", logged)
	}
	review, err := s.postReview(ctx, &submitted, targetRepo, req, read, write, author, listed)
	if err != nil {
		var text *reviewTextFailure
		if errors.As(err, &text) {
			if errors.As(text.err, new(*leakguard.Refusal)) {
				return fail(http.StatusUnprocessableEntity, "REVIEW_TEXT_REFUSED", text.Error(), nil)
			}
			return fail(http.StatusServiceUnavailable, "REVIEW_TEXT_CHECK_FAILED", text.Error(), err)
		}
		logged := fmt.Errorf("api: post a review as the review App: %w", err)
		if errors.Is(err, errAmbiguousReview) {
			return fail(http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS", fmt.Sprintf(
				"the review of %s#%d may already be posted, but its owner cannot be established: %v. This call posted or credited nothing new. Submit the same review again after a short wait, or inspect the pull request if multiple candidates remain",
				targetRepo, submitted.Number, err), logged)
		}
		return fail(http.StatusBadGateway, "GITHUB_WRITE_FAILED", fmt.Sprintf(
			"could not confirm the review of %s#%d: %v; it may already be posted. Submit the same review again. A retry first checks for the earlier review",
			targetRepo, submitted.Number, err), logged)
	}
	submitted.ReviewID, submitted.SubmittedAt = review.ID, review.SubmittedAt
	submitted.Assigned = assignment != nil
	if err := store.TransactScoped(ctx, s.pool, "finish a review submission", treelock.ForIssues(submitted.Issue), func(ctx context.Context, tx pgx.Tx) error {
		if err := s.records.PutSubmittedReview(ctx, tx, submitted); err != nil || assignment == nil {
			return err
		}
		return s.records.CompleteReviewAssignment(ctx, tx, *assignment)
	}); err != nil {
		return fail(http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"GitHub took review %d, and the daemon could not record it; submit the same review again to recover the earlier review", review.ID), err)
	}
	return ReviewSubmitResponse{ReviewID: review.ID, Head: submitted.Head}, nil, nil
}

// reviewRequestKey is the idempotency key of a review submission. A stopped reviewer's approval
// carries its session, so one claim's live and stopped submissions of the same review are separate
// records. The field is omitted when empty, so a live submission encodes exactly as before this
// feature and every key already stored still matches (TestALiveReviewKeepsItsStoredKey).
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
	assignment          *record.ReviewAssignment
	assignedBeforeMerge string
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
		case own.State != record.PullRequestOpen && own.State != record.PullRequestMerged || !commitid.Valid(own.HeadSHA):
			return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_NO_PULL_REQUEST", Message: fmt.Sprintf(
				"the record holds pull request %s#%d of %s %s at head %q, and only an open or merged pull request at a full head takes a review; nothing was posted",
				own.Repo, own.Number, issue.Key, own.State, own.HeadSHA)}, nil
		}
		if role != claim.RoleReviewer {
			return reviewSubmissionTarget{PullRequest: *own}, nil, nil
		}
		target = own
	}
	var completing *record.ReviewAssignment
	var assignedBeforeMerge string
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
		case target == nil && len(position.plan.MergingTasks()) <= 1:
			assigned, err = record.ActiveReviewAssignment(ctx, s.records, tx, issue.Key)
		case target != nil && role == claim.RoleReviewer:
			assigned, err = record.ActiveReviewAssignment(ctx, s.records, tx, issue.Key)
		}
		if named == nil || target != nil && target.State == record.PullRequestMerged {
			if assigned != nil && assigned.Number == own.Number && strings.EqualFold(assigned.Repo, own.Repo) {
				switch {
				case assigned.Head == own.HeadSHA:
					completing = assigned
				case own.State == record.PullRequestMerged:
					assignedBeforeMerge = assigned.Head
				}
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
		return reviewSubmissionTarget{PullRequest: *target, assignment: completing, assignedBeforeMerge: assignedBeforeMerge}, nil, nil
	}
	return reviewSubmissionTarget{}, &intake.Refusal{Status: http.StatusConflict, Code: "REVIEW_PULL_REQUEST_NOT_ASSIGNED", Message: fmt.Sprintf(
		"%s#%d is neither the pull request of this claim's task of %s, an open pull request the issue links that the task works, nor the pull request a review assignment of the issue records; nothing was posted",
		named.Repo, named.Number, issue.Key)}, nil
}

func (s *server) reviewClients(ctx context.Context, issue, targetRepo string, stopped bool) (read, write githubrest.Client, author string, err error) {
	recorded, err := ghrepo.Parse("the repository of "+issue+"'s reviewed pull request", targetRepo)
	if err != nil {
		return read, write, "", err
	}
	repository := s.serving(recorded)
	api := githubrest.RepositoryAPI(s.githubAPI, repository)
	var lease appauth.Lease
	if stopped {
		scoped, ok := s.tokens.(appauth.RepositoryTokens)
		if !ok {
			return read, write, "", errors.New("no repository-scoped GitHub write credential is configured")
		}
		role := appauth.RepositoryLeaseRole{App: appauth.Review, Profile: string(claim.RoleReviewer)}
		if lease, err = scoped.RepositoryToken(ctx, role, repository); err != nil {
			return read, write, "", fmt.Errorf("get the claim's repository-scoped GitHub write credential: %w", err)
		}
		if lease.Token == "" {
			return read, write, "", errors.New("the claim's repository-scoped GitHub write credential is empty")
		}
		readLease, readErr := s.tokens.ReadToken(ctx, appauth.Review, repository.Owner())
		if readErr != nil {
			return read, write, "", fmt.Errorf("get the review App's read-only GitHub credential: %w", readErr)
		}
		if readLease.Token == "" {
			return read, write, "", errors.New("the review App's read-only GitHub credential is empty")
		}
		read = githubrest.Client{Token: readLease.Token, API: api}
	} else {
		if lease, err = s.tokens.Token(ctx, appauth.Review, repository.Owner()); err != nil {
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

// postReview reads with read and creates with write. A live submission passes the same client for
// both; a stopped reviewer's approval reads with the App's read-only lease and creates with a
// lease narrowed to the claim's repository.
func (s *server) postReview(ctx context.Context, submitted *record.SubmittedReview, targetRepo string, req ReviewSubmitRequest,
	read, write githubrest.Client, author string, listed []githubReview,
) (githubReview, error) {
	if submitted.AttemptedAt != nil && submitted.Before == nil {
		return githubReview{}, fmt.Errorf("%w: the submission has no pre-create review list", errAmbiguousReview)
	}
	body := reviewPostBody(*submitted, req.Body)
	before := make(map[int64]struct{}, len(submitted.Before))
	for _, id := range submitted.Before {
		before[id] = struct{}{}
	}
	path := fmt.Sprintf("/pulls/%d/reviews", submitted.Number)
	var recovered githubReview
	for _, review := range listed {
		if _, existed := before[review.ID]; submitted.AttemptedAt == nil || existed || !matches(review, submitted, body, author) {
			continue
		}
		var other *record.SubmittedReview
		if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			other, err = ghrepo.Under(s.renames, targetRepo, func(repo string) (*record.SubmittedReview, error) {
				return s.records.SubmittedReviewOf(ctx, tx, repo, review.ID)
			})
			return err
		}); err != nil {
			return githubReview{}, fmt.Errorf("read whether review %d of %s#%d is recorded: %w", review.ID, targetRepo, submitted.Number, err)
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
	if submitted.AttemptedAt != nil && s.now().UTC().Sub(*submitted.AttemptedAt) < reviewRetryWait {
		return githubReview{}, fmt.Errorf("%w: the prior create has no visible matching review yet and its two-minute retry wait has not ended", errAmbiguousReview)
	}
	if err := s.checkReviewText(ctx, targetRepo, submitted.Number, req, body); err != nil {
		return githubReview{}, err
	}
	submitted.Before = make([]int64, len(listed))
	for at, review := range listed {
		submitted.Before[at] = review.ID
	}
	now := s.now().UTC()
	submitted.AttemptedAt = &now
	if err := store.TransactScoped(ctx, s.pool, "record a review post attempt", treelock.ForIssues(submitted.Issue), func(ctx context.Context, tx pgx.Tx) error {
		return s.records.SetSubmittedReviewAttempt(ctx, tx, *submitted)
	}); err != nil {
		return githubReview{}, err
	}
	var review githubReview
	if err := write.Post(ctx, path, githubReviewCreate{CommitID: submitted.Head, Event: githubReviewEvents[submitted.Event], Body: body,
		Comments: req.Comments}, &review); err != nil {
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status >= 400 && answer.Status < 500 {
			submitted.AttemptedAt = nil
			if clearErr := store.TransactScoped(ctx, s.pool, "clear a refused review post attempt", treelock.ForIssues(submitted.Issue), func(ctx context.Context, tx pgx.Tx) error {
				return s.records.SetSubmittedReviewAttempt(ctx, tx, *submitted)
			}); clearErr != nil {
				return githubReview{}, errors.Join(err, clearErr)
			}
		}
		return githubReview{}, err
	}
	if !matches(review, submitted, body, author) {
		return githubReview{}, fmt.Errorf("GitHub answered the review of %s#%d with a missing id or different author, head, event or body", targetRepo, submitted.Number)
	}
	return review, nil
}

type reviewTextFailure struct {
	field string
	err   error
}

func (f *reviewTextFailure) Error() string {
	return fmt.Sprintf("%s: %v; this call made no GitHub write", f.field, f.err)
}

func (s *server) checkReviewText(ctx context.Context, targetRepo string, number int, req ReviewSubmitRequest, body string) error {
	repository := s.serving(ghrepo.MustParse(targetRepo))
	base := os.Environ()
	checker, err := leakguard.New(leakguard.Options{Env: base}).Resolve()
	if err != nil && (!leakguard.NoneNamed(err) || s.leakCheck.Configured()) {
		return &reviewTextFailure{field: "body", err: &leakguard.SetupFailure{
			What: leakguard.WhatGhCall, Why: leakguard.WhyNoCheck, Err: err,
		}}
	}
	keeps := leakguard.TokenChildKeeps(base, leakguard.DirectoryToken, "")
	env := make([]string, 0, len(base)+2)
	for _, pair := range base {
		name, value, _ := strings.Cut(pair, "=")
		switch name {
		case "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", leakguard.PrivateNamesConfigVar:
			env = append(env, pair)
		default:
			if keeps(name, value) {
				env = append(env, pair)
			}
		}
	}
	if s.privateNameRulesFile != "" {
		env = append(env, leakguard.RulesFileVar+"="+s.privateNameRulesFile)
	}
	if s.leakCheck.Configured() {
		env = append(env, leakguard.CheckerVar+"="+s.leakCheck.ManifestSHA256)
	}
	guard := leakguard.New(leakguard.Options{Check: checker, Env: env, FreshVisibility: true, Visibility: func(ctx context.Context, _ string) (leakguard.Visibility, error) {
		if s.repositoryVisibilityRead == nil {
			return "", errors.New("repository visibility is unavailable")
		}
		visibility, _, err := s.repositoryVisibilityRead(ctx, repository)
		return leakguard.Visibility(visibility), err
	}})
	check := func(field, text string) error {
		_, err := guard.GhCall(ctx, leakguard.GhRequest{
			Args: []string{"pr", "review", strconv.Itoa(number), "--repo", repository.String(), "--comment", "--body", text},
			Repo: repository.String(), PrivateNames: ghrepo.IsLegion(repository.Owner(), repository.Name()),
			Sent: &leakguard.GhSent{},
		})
		if err != nil {
			return &reviewTextFailure{field: field, err: err}
		}
		return nil
	}
	if err := check("body", body); err != nil {
		return err
	}
	for at, comment := range req.Comments {
		if err := check(fmt.Sprintf("comments[%d].body", at), comment.Body); err != nil {
			return err
		}
	}
	return nil
}

func matches(review githubReview, submitted *record.SubmittedReview, body, author string) bool {
	return review.ID != 0 && strings.EqualFold(review.User.Login, author) && review.CommitID == submitted.Head &&
		strings.EqualFold(review.State, githubReviewStates[submitted.Event]) && review.Body == body
}

func reviewPostBody(submitted record.SubmittedReview, body string) string {
	var entry string
	if submitted.Entry > 0 {
		entry = strconv.FormatInt(submitted.Entry, 10)
	}
	encoded, err := json.Marshal(struct {
		Session string `json:"session"`
		Phase   string `json:"phase"`
		Head    string `json:"head"`
		Entry   string `json:"entry,omitempty"`
	}{submitted.Session, "review", submitted.Head, entry})
	if err != nil {
		panic(fmt.Sprintf("api: encode a review's Legion footer: %v", err))
	}
	footer := "<!-- legion: " + string(encoded) + " -->"
	if body == "" {
		return footer
	}
	return body + "\n\n" + footer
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
