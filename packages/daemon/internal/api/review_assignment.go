package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ReviewAssignRequest is an architect's assignment of a pull request to the reviewer of an issue
// of its tree (assign_review): the reviewer of Issue reviews pull request PullRequest of Repo, the
// issue's own repository, at Head, the full commit ID.
type ReviewAssignRequest struct {
	GrantID     string `json:"grantId"`
	Issue       string `json:"issue"`
	Repo        string `json:"repo"`
	PullRequest int    `json:"pullRequest"`
	Head        string `json:"head"`
}

// ReviewAssignCaller is the caller kind of reviewAssign's GitHub calls, which the daemon's rate
// reading and its github_rate messages count its calls on each installation by.
const ReviewAssignCaller = "review_assign"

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
	case !reviewround.IsHead(req.Head):
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_HEAD", fmt.Sprintf(
			"head %q is no full commit ID: name the pull request's head as GitHub spells it, 40 lower-case hexadecimal characters; nothing was recorded", req.Head))
		return
	}
	grant, issue, treeRun, ok := s.assigningArchitect(w, r, req.GrantID, req.Issue)
	if !ok {
		return
	}
	repository, err := ghrepo.Parse("repo", req.Repo)
	if err != nil || (!strings.EqualFold(req.Repo, issue.Repo) && !strings.EqualFold(req.Repo, issue.GitHubRepo)) {
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_REPOSITORY_MISMATCH", fmt.Sprintf(
			"%s is not the repository of %s, %s: its reviewer reads the commits in %s's workspace, which holds that repository alone; nothing was recorded",
			req.Repo, issue.Key, issue.Repo, issue.Key))
		return
	}
	if s.assignmentRefused(w, r, issue.Key, repository, req.PullRequest) {
		return
	}
	if !s.pullRequestAt(w, r, repository, req.PullRequest, req.Head) {
		return
	}
	assigned := record.ReviewAssignment{Issue: issue.Key, Generation: issue.Generation, TreeGeneration: treeRun, Repo: repository.String(),
		Number: req.PullRequest, Head: req.Head, AssignedBy: string(grant.Claim), AssignedAt: time.Now().UTC()}
	var refusal *assignmentRefusal
	err = store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if refusal, assigned.OwnPullRequest, err = s.assignmentRefusalOf(ctx, tx, issue.Key, repository, req.PullRequest); err != nil || refusal != nil {
			return err
		}
		return s.records.PutReviewAssignment(ctx, tx, assigned)
	})
	switch {
	case err == nil && refusal != nil:
		s.writeFailure(w, r, http.StatusConflict, refusal.code, refusal.message)
		return
	case errors.Is(err, record.ErrReviewAssignmentStale):
		s.writeFailure(w, r, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE", fmt.Sprintf(
			"%s left generation %d, or its tree left run %d, at which its architect was read, while the route read GitHub; nothing was recorded: assign it again",
			issue.Key, issue.Generation, treeRun))
		return
	}
	if err != nil {
		s.logRequestFailure(r, err, "api: record a review assignment", "issue", issue.Key)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not record the review assignment; nothing was recorded")
		return
	}
	s.log.Info("api: an architect assigned a review", "issue", issue.Key, "repo", assigned.Repo,
		"pullRequest", assigned.Number, "head", assigned.Head, "architect", assigned.AssignedBy)
	if stopping := s.retryFailedReviewer(r, issue.Key, grant.Claim); stopping != "" {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "DAEMON_STOPPING", fmt.Sprintf(
			"%s's assignment of %s#%d at %s is recorded, and its reviewer, which failed on a moved head, was not started again (%s): assign it again once the daemon is back",
			issue.Key, assigned.Repo, assigned.Number, assigned.Head, stopping))
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
}

func (s *server) assigningArchitect(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, record.Issue, uint64, bool) {
	grant, ok := s.architectGrant(w, r, grantID)
	if !ok {
		return credential.Grant{}, record.Issue{}, 0, false
	}
	var recorded, root *record.Issue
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
			root, err = s.records.Issue(ctx, tx, recorded.Tree)
			return err
		})
	}
	if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) {
		return credential.Grant{}, record.Issue{}, 0, false
	}
	if root == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf(
			"could not read %s, the root of %s's tree; nothing was recorded", recorded.Tree, recorded.Key))
		return credential.Grant{}, record.Issue{}, 0, false
	}
	return grant, *recorded, root.TreeRun(), true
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

type assignmentRefusal struct{ code, message string }

func (s *server) assignmentRefusalOf(ctx context.Context, tx pgx.Tx, issue string, repository ghrepo.Repository, number int) (
	refusal *assignmentRefusal, own int, err error) {
	ownRow, err := s.records.MergePullRequestRow(ctx, tx, issue)
	if err != nil {
		return nil, 0, err
	}
	if ownRow != nil {
		own = ownRow.Number
		if ownRow.State == record.PullRequestOpen {
			return &assignmentRefusal{code: "OWN_PULL_REQUEST_OPEN", message: fmt.Sprintf(
				"%s's own pull request %s#%d is open, and its reviewer reviews that one; nothing was recorded", issue, ownRow.Repo, ownRow.Number)}, own, nil
		}
	}
	holder := ""
	if row, err := s.records.PullRequestRowByNumber(ctx, tx, repository.String(), number); err != nil {
		return nil, own, err
	} else if row != nil {
		holder = row.Issue + "'s pull request"
	} else if link, err := s.records.PullRequestLinkOf(ctx, tx, repository.String(), number); err != nil {
		return nil, own, err
	} else if link != nil {
		holder = "a pull request " + link.Issue + " links"
	}
	if holder == "" {
		return nil, own, nil
	}
	return &assignmentRefusal{code: "PULL_REQUEST_RECORDED", message: fmt.Sprintf(
		"%s#%d is %s, which that issue's own reviewer reviews; nothing was recorded", repository, number, holder)}, own, nil
}

func (s *server) assignmentRefused(w http.ResponseWriter, r *http.Request, issue string, repository ghrepo.Repository, number int) bool {
	var refusal *assignmentRefusal
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		refusal, _, err = s.assignmentRefusalOf(ctx, tx, issue, repository, number)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the records of a pull request a review is assigned", "repo", repository.String(), "pullRequest", number)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the records of the pull request; nothing was recorded")
		return true
	}
	if refusal == nil {
		return false
	}
	s.writeFailure(w, r, http.StatusConflict, refusal.code, refusal.message)
	return true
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
