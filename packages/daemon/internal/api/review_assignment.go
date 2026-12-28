package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type ReviewAssignRequest struct {
	GrantID     string `json:"grantId"`
	Issue       string `json:"issue"`
	Repo        string `json:"repo"`
	PullRequest int    `json:"pullRequest"`
	Head        string `json:"head"`
}

const ReviewAssignCaller = "review_assign"

var errReviewTreeLingering = errors.New("the tree of the assigned review is lingering")
var errReviewAssignmentInProgress = errors.New("its reviewer still owes a report")
var errReviewAssignmentRetried = errors.New("the delivered review is already assigned")

type reviewAssignmentAuthority struct {
	grant   credential.Grant
	issue   record.Issue
	treeRun uint64
	active  *record.ReviewAssignment
}

func (s *server) reviewAssign(w http.ResponseWriter, r *http.Request) {
	var req ReviewAssignRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"repo", req.Repo}, field{"head", req.Head}) {
		return
	}
	switch {
	case !claim.IsIssueKey(req.Issue):
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	case req.PullRequest < 1:
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_PULL_REQUEST", "pullRequest must be the number of the pull request the reviewer reviews")
		return
	case !commitid.Valid(req.Head):
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_HEAD", fmt.Sprintf(
			"head %q is no full commit ID: name the pull request's head as GitHub spells it, %s; nothing was recorded", req.Head, commitid.Words))
		return
	}
	authority, ok := s.assigningArchitect(w, r, req.GrantID, req.Issue)
	if !ok {
		return
	}
	grant, issue, treeRun := authority.grant, authority.issue, authority.treeRun
	repository, err := ghrepo.Parse("repo", req.Repo)
	if err != nil || (!strings.EqualFold(req.Repo, issue.Repo) && !strings.EqualFold(req.Repo, issue.GitHubRepo)) {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_REPOSITORY_MISMATCH", fmt.Sprintf(
			"%s is not the repository of %s, %s: its reviewer reads the commits in %s's workspace, which holds that repository alone; nothing was recorded",
			req.Repo, issue.Key, issue.Repo, issue.Key))
		return
	}
	if s.answerActiveDeliveredReview(w, r, issue.Key, activeDeliveredReviewRetry(authority.active, req)) {
		return
	}
	if !s.pullRequestAt(w, r, repository, req.PullRequest, req.Head) {
		return
	}
	assigned := record.ReviewAssignment{Issue: issue.Key, Generation: issue.Generation, TreeGeneration: treeRun, Repo: repository.String(),
		Number: req.PullRequest, Head: req.Head, AssignedBy: string(grant.Claim), AssignedAt: s.now().UTC()}
	err = store.TransactScoped(r.Context(), s.pool, "record a review assignment", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		own, err := s.records.MergePullRequestRow(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if own != nil {
			assigned.OwnPullRequest = own.Number
		}
		current, err := s.records.Issue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if current == nil || current.Generation != issue.Generation || current.Tree != issue.Tree {
			return record.ErrReviewAssignmentStale
		}
		owned, err := record.ArchitectOfTree(ctx, s.records, tx, grant.Claim, *current)
		if err != nil {
			return err
		}
		if !owned {
			return record.ErrReviewAssignmentStale
		}
		active, err := s.currentDeliveredAssignment(ctx, tx, *current)
		if err != nil {
			return err
		}
		if err := activeDeliveredReviewRetry(active, req); err != nil {
			return err
		}
		assigned.Delivered, err = record.ReviewOfDelivery(ctx, s.records, tx, *current, assigned, s.renames)
		if err != nil {
			return err
		}
		if d := assigned.Delivered; d != nil {
			root, err := s.records.Issue(ctx, tx, current.Tree)
			if err != nil {
				return err
			}
			if root == nil || root.TreeRun() != assigned.TreeGeneration {
				return record.ErrReviewAssignmentStale
			}
			if root.Lingers() {
				return errReviewTreeLingering
			}
			row, err := record.NewOutboxRow(issue.Key, record.SuperviseRequest{Op: "start", Tree: current.Tree,
				Role: claim.RoleReviewer, Claim: d.Worker, Agent: d.SessionAgent(), Generation: assigned.Generation, DeliveredReview: true,
				Task: deliveredReviewTask(assigned, d)}, assigned.AssignedAt)
			if err != nil {
				return err
			}
			d.Entry, err = s.records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
		}
		return s.records.PutReviewAssignment(ctx, tx, assigned)
	})
	if errors.Is(err, record.ErrReviewAssignmentStale) {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE", fmt.Sprintf(
			"%s left generation %d, or its tree left run %d, at which its architect was read, while the route read GitHub; nothing was recorded: assign it again",
			issue.Key, issue.Generation, treeRun))
		return
	}
	if errors.Is(err, errReviewTreeLingering) {
		s.writeFailure(w, r, http.StatusConflict, "TREE_LINGERING", fmt.Sprintf(
			"The tree %s is lingering. Assign the review of %s after its tree can run again.", issue.Tree, issue.Key))
		return
	}
	if s.answerActiveDeliveredReview(w, r, issue.Key, err) {
		return
	}
	var refusal *record.DeliveredReviewRefusal
	if errors.As(err, &refusal) {
		code := "ASSIGNED_REVIEW_NOT_RUNNABLE"
		if refusal.NotIndependent {
			code = "ASSIGNED_REVIEW_NOT_INDEPENDENT"
		}
		s.writeFailure(w, r, http.StatusConflict, code, fmt.Sprintf("Cannot assign a delivered review of %s#%d at %s for %s. %s",
			assigned.Repo, assigned.Number, assigned.Head, issue.Key, refusal.Reason))
		return
	}
	if err != nil {
		s.logRequestFailure(r, err, "api: record a review assignment", "issue", issue.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not record the review assignment; nothing was recorded")
		return
	}
	s.log.Info("api: an architect assigned a review", "issue", issue.Key, "repo", assigned.Repo,
		"pullRequest", assigned.Number, "head", assigned.Head, "architect", assigned.AssignedBy)
	if stopping := s.retryAssignedReviewer(r, issue.Key, grant.Claim, assigned.Delivered != nil); stopping != "" {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "DAEMON_STOPPING", fmt.Sprintf(
			"%s's assignment of %s#%d at %s is recorded, and its reviewer, which failed on a moved head, was not started again (%s): assign it again once the daemon is back",
			issue.Key, assigned.Repo, assigned.Number, assigned.Head, stopping))
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
}

func deliveredReviewTask(assigned record.ReviewAssignment, review *record.DeliveredReview) string {
	var task strings.Builder
	fmt.Fprintf(&task, "Review the delivered head %s of %s#%d and its joined inputs.\n\n", assigned.Head, assigned.Repo, assigned.Number)
	task.WriteString("Recorded join input pins\n\n")
	if len(review.JoinPins) == 0 {
		task.WriteString("None.\n")
	}
	for _, id := range slices.Sorted(maps.Keys(review.JoinPins)) {
		fmt.Fprintf(&task, "- %s at %s\n", id, review.JoinPins[id])
	}
	task.WriteString("\nAssigned implementation targets\n\n")
	for _, id := range slices.Sorted(maps.Keys(review.Targets)) {
		fmt.Fprintf(&task, "- %s at %s\n", id, review.Targets[id].Head)
	}
	task.WriteString("\nSubmit your review at that head, then complete the review handoff at the same head. " +
		"If you request changes, list every failed assigned task ID exactly once in failed_tasks on handoff_complete.")
	return task.String()
}

func activeDeliveredReviewRetry(active *record.ReviewAssignment, req ReviewAssignRequest) error {
	if active == nil {
		return nil
	}
	if active.Number == req.PullRequest && active.Head == req.Head && strings.EqualFold(active.Repo, req.Repo) {
		return errReviewAssignmentRetried
	}
	return fmt.Errorf("%w on %s#%d at %s", errReviewAssignmentInProgress, active.Repo, active.Number, active.Head)
}

func (s *server) answerActiveDeliveredReview(w http.ResponseWriter, r *http.Request, issue string, err error) bool {
	switch {
	case errors.Is(err, errReviewAssignmentRetried):
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
		return true
	case errors.Is(err, errReviewAssignmentInProgress):
		s.writeFailure(w, r, http.StatusConflict, "ASSIGNED_REVIEW_IN_PROGRESS",
			fmt.Sprintf("Cannot replace the delivered review of %s because %v.", issue, err))
		return true
	default:
		return false
	}
}

func (s *server) currentDeliveredAssignment(ctx context.Context, tx pgx.Tx, issue record.Issue) (*record.ReviewAssignment, error) {
	if record.OutOfWorkflow(issue.Status) {
		return nil, nil
	}
	active, err := record.ActiveReviewAssignment(ctx, s.records, tx, issue.Key)
	if err != nil || active == nil {
		return nil, err
	}
	stored, err := record.CurrentDeliveredReview(ctx, s.records, tx, issue, *active)
	if err != nil || stored == nil {
		return nil, err
	}
	for task := range active.Delivered.Targets {
		if record.IndependentAssignedReview(stored, *active.Delivered, task) {
			return active, nil
		}
	}
	return nil, nil
}

func (s *server) assigningArchitect(w http.ResponseWriter, r *http.Request, grantID, issue string) (reviewAssignmentAuthority, bool) {
	grant, ok := s.architectGrant(w, r, grantID)
	if !ok {
		return reviewAssignmentAuthority{}, false
	}
	var recorded, root *record.Issue
	var active *record.ReviewAssignment
	owned := false
	err := errors.New("record dependencies are unavailable")
	if s.pool != nil && s.records != nil {
		err = store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if recorded, err = s.records.Issue(ctx, tx, issue); err != nil || recorded == nil {
				return err
			}
			if owned, err = record.ArchitectOfTree(ctx, s.records, tx, grant.Claim, *recorded); err != nil {
				return err
			}
			if root, err = s.records.Issue(ctx, tx, recorded.Tree); err != nil || root == nil {
				return err
			}
			active, err = s.currentDeliveredAssignment(ctx, tx, *recorded)
			return err
		})
	}
	if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) {
		return reviewAssignmentAuthority{}, false
	}
	if root == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"could not read %s, the root of %s's tree; nothing was recorded", recorded.Tree, recorded.Key))
		return reviewAssignmentAuthority{}, false
	}
	return reviewAssignmentAuthority{grant: grant, issue: *recorded, treeRun: root.TreeRun(), active: active}, true
}

func (s *server) retryAssignedReviewer(r *http.Request, issue string, architect claim.Token, delivered bool) string {
	if delivered {
		return ""
	}
	return s.retryFailedReviewer(r, issue, architect)
}

func (s *server) retryFailedReviewer(r *http.Request, issue string, architect claim.Token) (stopping string) {
	token, err := s.workerToken(r.Context(), issue, claim.RoleReviewer, "")
	if err != nil {
		s.logRequestFailure(r, err, "api: read the reviewer an assignment retries", "issue", issue)
		return ""
	}
	m, ok := s.supervisor.Machine(token)
	if !ok {
		return ""
	}
	if c := m.View().Claim; c.State != supervise.StateFailed || c.FailureCause != supervise.CauseAssignedHeadMoved {
		return ""
	}
	ctx, decided := s.decision(r, token)
	_, err = m.PrepareAskedRetry(ctx, supervise.Asker(architect), false)
	decided()
	if err != nil {
		s.logRequestFailure(r, err, "api: empty the failed launches of the reviewer an assignment retries", "claim", token)
		return ""
	}
	underWay, stopping, err := s.startUnderWay(r, m, token, "retry", supervise.RequestRetry{Claim: token})
	switch {
	case stopping != "":
		s.log.Info("api: the daemon's stop refused the retry of the reviewer an assignment names", "issue", issue, "claim", token, "refusal", stopping)
		return stopping
	case err != nil:
		s.logRequestFailure(r, err, "api: retry the reviewer an assignment names", "claim", token)
		return ""
	}
	s.log.Info("api: an assignment retried the issue's failed reviewer", "issue", issue, "claim", token, "architect", architect, "underWay", underWay)
	return ""
}

func (s *server) pullRequestAt(w http.ResponseWriter, r *http.Request, repository ghrepo.Repository, number int, head string) bool {
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return false
	}
	ctx := githubrate.WithCaller(r.Context(), ReviewAssignCaller)
	serving := s.serving(repository)
	unread := func(err error) bool {
		s.logRequestFailure(r, err, "api: read a pull request a review is assigned", "repo", repository.String(), "pullRequest", number)
		s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_UNREAD", fmt.Sprintf(
			"could not read %s#%d from GitHub (%v); nothing was recorded: assign it again", repository, number, err))
		return false
	}
	lease, err := s.tokens.Token(ctx, appauth.Review, serving.Owner())
	if err != nil {
		return unread(fmt.Errorf("mint the review App token for %s: %w", serving, err))
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, serving)}
	var pull githubrest.PullRequest
	if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", number), &pull); err != nil {
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
			s.writeFailure(w, r, http.StatusNotFound, "PULL_REQUEST_NOT_FOUND", fmt.Sprintf(
				"GitHub knows no pull request %s#%d; nothing was recorded", repository, number))
			return false
		}
		return unread(err)
	}
	if pull.Number != number {
		return unread(fmt.Errorf("GitHub answered pull request #%d", pull.Number))
	}
	if !pull.HeadInBase() {
		from := pull.HeadRepository()
		if from == "" {
			from = "a fork GitHub no longer has"
		}
		s.writeFailure(w, r, http.StatusConflict, "PULL_REQUEST_FROM_FORK", fmt.Sprintf(
			"the head of %s#%d lives in %s, not in %s: its reviewer would fetch an outside repository's commits into the issue's workspace; nothing was recorded",
			repository, number, from, pull.BaseRepository()))
		return false
	}
	if pull.Head.SHA != head {
		s.writeFailure(w, r, http.StatusConflict, "HEAD_NOT_CURRENT", fmt.Sprintf(
			"GitHub answers %s#%d at head %s, not %s; nothing was recorded: assign the head the reviewer is to review, which GitHub answers",
			repository, number, pull.Head.SHA, head))
		return false
	}
	return true
}
