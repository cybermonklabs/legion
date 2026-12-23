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

// reviewAssignCaller is the caller kind of reviewAssign's GitHub calls, which the daemon's rate
// reading counts its calls on each installation by.
const reviewAssignCaller = "review_assign"

// reviewAssign records the pull request and head an architect assigns the reviewer of an issue of
// its tree (record.ReviewAssignment), which a launch of that reviewer reviews while the issue's own
// pull request is not open (the daemon's recordedReviewPR), and answers the empty object. A link
// or record of the assigned pull request does not change the assignment. The route replaces the
// issue's last assignment, and nothing else updates it after a push to the pull
// request: a launch at a head GitHub no longer answers waits for the architect's next assignment,
// for at most the bound of a first message's keep, and then fails under its own cause
// (supervise.CauseAssignedHeadMoved; the daemon's readReviewBase). Once it records the assignment
// it retries a reviewer of the issue that failed under that cause, and no other failed reviewer
// (retryFailedReviewer), so the assignment the failure names is the whole fix; it answers once that
// retry's launch is written, not once its start has ended, and answers 503 DAEMON_STOPPING, the
// assignment recorded, where the daemon's stop refused that retry, so the architect assigns it
// again once the daemon is back. A process the reviewer runs at another head is started again at
// the assigned one at the end of its turn, and before the daemon hands it a task or a message the
// daemon holds for it (supervise's reviewHeadHolds); a message an architect sends the reviewer
// through Envoy reaches the process it runs then. Its refusals record nothing; among them:
//   - a grant that is no architect's (ARCHITECT_REQUIRED), the reviewer's own among them, so no
//     reviewer chooses its own commits, and an architect of another tree (ISSUE_OUTSIDE_TREE);
//   - a head that is no full commit ID (INVALID_HEAD), and no pull request (INVALID_PULL_REQUEST);
//   - a repository other than the issue's own (REVIEW_REPOSITORY_MISMATCH): the reviewer reads
//     the commits in the issue's shared workspace, whose clone fetches from that repository;
//   - an issue whose own pull request is open (OWN_PULL_REQUEST_OPEN), naming it: its reviewer
//     reviews that one, which every launch reads first;
//   - a pull request GitHub does not know (PULL_REQUEST_NOT_FOUND), one whose head lives in a fork,
//     which the reviewer would fetch into the issue's workspace (PULL_REQUEST_FROM_FORK), one GitHub
//     answers at another head (HEAD_NOT_CURRENT), and a read of it that fails (GITHUB_UNREAD), which
//     the architect tries again;
//   - an issue that left the generation its architect's authority was read at, or whose tree left
//     the run read with it, while the route read GitHub (REVIEW_ASSIGNMENT_STALE), a next change
//     and a re-admission of the tree's root among them: an assignment is of the run it was written
//     in, so the architect of the new run assigns it again.
//
// The assignment is a record of its own, which no workflow decision reads, so the route applies no
// fact. It is bound to the issue's generation and its tree's run (record.ReviewAssignment's
// Generation and TreeGeneration) and to the issue's own pull request the write read
// (OwnPullRequest), and each clear of a generation that covers the issue deletes it (record's
// clearReviewAssignments).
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
	if s.refuseOpenOwnPullRequest(w, r, issue.Key) {
		return
	}
	if !s.pullRequestAt(w, r, repository, req.PullRequest, req.Head) {
		return
	}
	assigned := record.ReviewAssignment{Issue: issue.Key, Generation: issue.Generation, TreeGeneration: treeRun, Repo: repository.String(),
		Number: req.PullRequest, Head: req.Head, AssignedBy: string(grant.Claim), AssignedAt: time.Now().UTC()}
	// The issue can open its own pull request while GitHub answers. Recheck it before writing
	// so its own review keeps precedence and the assignment binds to the same read.
	var refusal string
	err = store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if assigned.OwnPullRequest, refusal, err = s.reviewAssignmentBasis(ctx, tx, issue.Key); err != nil || refusal != "" {
			return err
		}
		return s.records.PutReviewAssignment(ctx, tx, assigned)
	})
	switch {
	case err == nil && refusal != "":
		s.writeFailure(w, r, http.StatusConflict, "OWN_PULL_REQUEST_OPEN", refusal)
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

// assigningArchitect authorizes an architect's assignment of the reviewer of issue as
// architectForIssue does (an architect of the issue's tree now, record.ArchitectOfTree, answering
// its refusals the same way), and answers the issue's record and the run of its tree, its root's
// record.Issue.TreeRun, read in one snapshot of the record with that authority: the run the
// assignment is bound to is the one the architect's authority was read in
// (record.ReviewAssignment.TreeGeneration).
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

// retryFailedReviewer retries the reviewer of issue where its claim failed on the refusal of a
// launch whose assigned pull request GitHub answers at another head (the daemon's readReviewBase),
// once architect's assignment is recorded, and answers the daemon's stop's refusal where the stop
// refused that retry, "" otherwise. The claim records that failure as its cause
// (supervise.CauseAssignedHeadMoved), which the machine reads off the refusal's type and never off
// its text, since a launch error can quote any text a repository author writes (a role file's
// mode, which prompts.ParseRepositoryRole quotes). The architect's other retry, retry_or_escalate,
// reaches only a held issue, which a reviewer outside its issue's phase never holds. A claim that
// is not failed, a retired one included, and one that failed under any other cause are left as
// they stand: emptying any failed claim's window would let repeated assignments restart a
// crash-looping reviewer around the hour's limit. The claim's window of failed launches is emptied
// first (supervise.Machine.ForgetLaunchFailures, naming architect), so the workflow's retry
// (supervise.RequestRetry) launches it at its turn of the pacing rather than at the hour's end, on
// the assignment just recorded. The retry is a start a route asks for, so it is posted as every
// such start is (startUnderWay): the route goes on once the launch is written rather than once the
// start has ended, and a daemon that is stopping begins none, which the caller answers. A retry
// that the machine refuses or that fails is logged and leaves the assignment recorded and the
// answer as it is.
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
	err = m.ForgetLaunchFailures(ctx, string(architect))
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

// reviewAssignmentBasis reads the number of issue's own pull request (0 for none). An open
// own pull request takes precedence over an assignment, so it also supplies a refusal.
func (s *server) reviewAssignmentBasis(ctx context.Context, tx pgx.Tx, issue string) (own int, refusal string, err error) {
	pr, err := s.records.MergePullRequestRow(ctx, tx, issue)
	if err != nil || pr == nil {
		return 0, "", err
	}
	if pr.State == record.PullRequestOpen {
		return pr.Number, fmt.Sprintf("%s's own pull request %s#%d is open, and its reviewer reviews that one; nothing was recorded",
			issue, pr.Repo, pr.Number), nil
	}
	return pr.Number, "", nil
}

// refuseOpenOwnPullRequest answers before reading GitHub when issue's own pull request is open
// or its record is unavailable.
func (s *server) refuseOpenOwnPullRequest(w http.ResponseWriter, r *http.Request, issue string) bool {
	var refusal string
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		_, refusal, err = s.reviewAssignmentBasis(ctx, tx, issue)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the issue's own pull request before assigning a review", "issue", issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue's own pull request; nothing was recorded")
		return true
	}
	if refusal == "" {
		return false
	}
	s.writeFailure(w, r, http.StatusConflict, "OWN_PULL_REQUEST_OPEN", refusal)
	return true
}

// pullRequestAt reads pull request number of repository from GitHub, on the review App's
// installation of the owner GitHub serves the repository under now (serving), and says whether
// GitHub answers it with its head in the repository itself (githubrest.PullRequest.HeadInBase), at
// head, answering the refusal itself where it does not.
func (s *server) pullRequestAt(w http.ResponseWriter, r *http.Request, repository ghrepo.Repository, number int, head string) bool {
	if s.tokens == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE", "GitHub token source is unavailable")
		return false
	}
	ctx := githubrate.WithCaller(r.Context(), reviewAssignCaller)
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
