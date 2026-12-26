package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const linkedDependencyMergePath = "/legion/v1/pull-requests/merge-dependency"

type LinkedMergeRequest struct {
	GrantID     string `json:"grantId"`
	Issue       string `json:"issue"`
	Repo        string `json:"repo"`
	PullRequest int    `json:"pullRequest"`
	Head        string `json:"head"`
}

type LinkedMergeResponse struct {
	Head               string `json:"head"`
	QueueEntry         string `json:"queueEntry"`
	QueueEvidence      string `json:"queueEvidence"`
	DependencyRecorded bool   `json:"dependencyRecorded"`
}

const (
	linkedQueueEnqueueConfirmed  = "enqueue_confirmed"
	linkedQueueObservedFinalRead = "observed_at_final_read"
)

type mergeQueueTokens interface {
	MergeQueueToken(context.Context, ghrepo.Repository) (appauth.Lease, error)
}

func (s *server) mergeLinkedPullRequest(w http.ResponseWriter, r *http.Request) {
	var req LinkedMergeRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"repo", req.Repo}, field{"head", req.Head}) {
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller || grant.Operator {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "a linked dependency merge requires a grant from the project's registered controller")
		return
	}
	if !claim.KeyOfProject(s.dispatchProject, req.Issue) {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OUTSIDE_PROJECT", "the issue must belong to this project")
		return
	}
	repo, err := ghrepo.Parse("repo", req.Repo)
	if err != nil || req.PullRequest < 1 || !reviewround.IsHead(req.Head) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_DEPENDENCY", "name a repository, a positive pull request number, and a full head commit ID")
		return
	}
	if s.pool == nil || s.records == nil || s.tokens == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "LINKED_MERGE_UNAVAILABLE", "the issue record or GitHub credential is unavailable")
		return
	}
	unlock := s.linkedMergeRequests.Lock(req.Issue)
	defer unlock()
	ctx, cancel := context.WithTimeout(githubrate.WithCaller(r.Context(), "merge_linked_pull_request"), 30*time.Second)
	defer cancel()
	issue, link, refusal, err := s.linkedMergeSubject(ctx, req, repo)
	if err != nil {
		s.linkedMergeRecordFailure(w, r, err)
		return
	}
	if refusal != "" {
		s.writeFailure(w, r, http.StatusConflict, refusal, linkedMergeRecordRefusal(refusal, req))
		return
	}
	target := s.serving(repo)
	if s.served != nil && !s.served(target) {
		s.writeFailure(w, r, http.StatusConflict, "REPOSITORY_NOT_SERVED", "this project does not serve the requested repository")
		return
	}
	read, err := s.tokens.ReadToken(ctx, appauth.Review, target.Owner())
	if err != nil {
		s.linkedMergeGitHubFailure(w, r, "could not get a GitHub read token", err)
		return
	}
	gh := githubrest.Client{Token: read.Token, API: githubrest.GraphQLEndpoint(s.githubAPI)}
	pull, checks, err := readLinkedQueuePull(ctx, gh, target, req.PullRequest, req.Head)
	if err != nil {
		s.linkedMergeGitHubFailure(w, r, "could not read the pull request and its checks", err)
		return
	}
	if pull == nil || pull.ID == "" || pull.GitHubID <= 0 || pull.Number != req.PullRequest || pull.State != "OPEN" || pull.Draft || pull.CrossRepository {
		s.writeFailure(w, r, http.StatusConflict, "PULL_REQUEST_NOT_OPEN", "the dependency must be an open, ready pull request from the same repository")
		return
	}
	if pull.Head != req.Head {
		s.writeFailure(w, r, http.StatusConflict, "HEAD_NOT_CURRENT", "the requested head does not match GitHub's current head")
		return
	}
	if _, builtIn := claim.BranchIssue(pull.Branch); builtIn {
		s.writeFailure(w, r, http.StatusConflict, "TASK_PULL_REQUEST", "the pull request belongs to a workflow branch. Request its merge through that workflow")
		return
	}
	allowedBase := func(branch string) bool { return s.nativeLinkedMerge != nil && s.nativeLinkedMerge(target, branch) }
	if !allowedBase(pull.Base) {
		s.writeFailure(w, r, http.StatusConflict, "NATIVE_QUEUE_REQUIRED", "the pull request's base is outside the configured native queue branches")
		return
	}
	repository := githubrest.Client{Token: read.Token, API: githubrest.RepositoryAPI(s.githubAPI, target)}
	rules, err := linkedQueueRules(ctx, repository, pull)
	if err != nil {
		s.linkedMergeGitHubFailure(w, r, "could not read the base branch rules", err)
		return
	}
	if code, reason := rules.permits(pull, checks); code != "" {
		s.writeFailure(w, r, http.StatusConflict, code, reason)
		return
	}

	if refusal, err := linkedQueueScope(ctx, gh, repository, target, pull.Base, allowedBase); err != nil {
		s.linkedMergeGitHubFailure(w, r, "could not verify GitHub's native queue branch scope", err)
		return
	} else if refusal != "" {
		s.log.Info("api: linked merge queue scope refused", "issue", req.Issue, "reason", refusal)
		s.writeFailure(w, r, http.StatusConflict, "NATIVE_QUEUE_REQUIRED", "GitHub's native queues extend outside the configured branches")
		return
	}

	entry := pull.QueueEntry.ID
	if entry == "" {
		tokens, ok := s.tokens.(mergeQueueTokens)
		if !ok {
			s.writeFailure(w, r, http.StatusServiceUnavailable, "LINKED_MERGE_UNAVAILABLE", "no repository-scoped GitHub App credential is configured")
			return
		}
		write, err := tokens.MergeQueueToken(ctx, target)
		if err != nil {
			s.linkedMergeGitHubFailure(w, r, "could not get a repository-scoped GitHub App credential", err)
			return
		}
		gh.Token = write.Token
	}
	if !s.confirmLinkedQueuePosition(ctx, w, r, gh, pull) {
		return
	}

	// GitHub can report a merge before it answers the enqueue. The link remains a prerequisite if
	// GitHub refuses this attempt or the head changes.
	marked, err := s.markLinkedMergeDependency(ctx, req, issue.Generation, link.Repo, pull.GitHubID)
	if err != nil {
		s.linkedMergeRecordFailure(w, r, err)
		return
	}
	if !marked {
		s.writeFailure(w, r, http.StatusConflict, "LINKED_MERGE_STALE", "the issue or its link changed while GitHub was read. Submit a new request")
		return
	}
	evidence := linkedQueueObservedFinalRead
	if entry == "" {
		evidence = linkedQueueEnqueueConfirmed
		entry, err = enqueueLinkedPull(ctx, gh, pull.ID, req.Head)
		if err != nil {
			s.linkedMergeGitHubFailure(w, r, "GitHub did not confirm the enqueue", err)
			return
		}
	} else if !s.confirmLinkedQueuePosition(ctx, w, r, gh, pull) {
		return
	}
	s.log.Info("api: linked merge dependency recorded", "session", grant.Session, "issue", req.Issue,
		"repo", target.String(), "pullRequest", req.PullRequest, "head", req.Head, "queueEntry", entry, "queueEvidence", evidence)
	s.writeAnswer(w, r, AnswerLinkedMerge, http.StatusOK, LinkedMergeResponse{
		Head: req.Head, QueueEntry: entry, QueueEvidence: evidence, DependencyRecorded: true,
	})
}

func (s *server) confirmLinkedQueuePosition(ctx context.Context, w http.ResponseWriter, r *http.Request, gh githubrest.Client, pull *linkedQueuePull) bool {
	still, err := linkedQueuePositionStillStands(ctx, gh, pull)
	if err != nil {
		s.linkedMergeGitHubFailure(w, r, "could not confirm the pull request's current base, head and queue entry", err)
		return false
	}
	if !still {
		s.writeFailure(w, r, http.StatusConflict, "LINKED_MERGE_STALE", "the pull request's base, head, state or queue entry changed. Submit a new request")
	}
	return still
}

func (s *server) linkedMergeSubject(ctx context.Context, req LinkedMergeRequest, repo ghrepo.Repository) (*record.Issue, *record.PullRequestLink, string, error) {
	var issue *record.Issue
	var link *record.PullRequestLink
	var refusal string
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = s.records.Issue(ctx, tx, req.Issue)
		if err != nil {
			return err
		}
		if !beforeDependencyMerge(issue) {
			refusal = "ISSUE_NOT_BEFORE_MERGING"
			return nil
		}
		link, refusal, err = s.verifiedLinkedMerge(ctx, tx, req, repo.String())
		return err
	})
	return issue, link, refusal, err
}

func (s *server) verifiedLinkedMerge(ctx context.Context, tx pgx.Tx, req LinkedMergeRequest, repo string) (*record.PullRequestLink, string, error) {
	link, err := ghrepo.Under(s.renames, repo, func(name string) (*record.PullRequestLink, error) {
		return s.records.PullRequestLinkOf(ctx, tx, name, req.PullRequest)
	})
	if err != nil {
		return nil, "", err
	}
	if link == nil || link.Issue != req.Issue || link.Refused != record.LinkRefusedNone {
		return nil, "PULL_REQUEST_NOT_LINKED", nil
	}
	pull, err := ghrepo.Under(s.renames, link.Repo, func(name string) (*record.PullRequest, error) {
		return s.records.PullRequestRowByNumber(ctx, tx, name, req.PullRequest)
	})
	if err != nil {
		return nil, "", err
	}
	if pull == nil || pull.Issue != req.Issue || pull.State != record.PullRequestOpen {
		return nil, "PULL_REQUEST_LINK_UNVERIFIED", nil
	}
	if pull.HeadSHA != req.Head {
		return nil, "HEAD_NOT_RECORDED", nil
	}
	return link, "", nil
}

func (s *server) markLinkedMergeDependency(ctx context.Context, req LinkedMergeRequest, generation uint64, repo string, githubID int64) (bool, error) {
	var marked bool
	err := store.TransactScoped(ctx, s.pool, "record a linked merge dependency", treelock.ForIssues(req.Issue), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, req.Issue)
		if err != nil || !beforeDependencyMerge(issue) || issue.Generation != generation {
			return err
		}
		if _, refusal, err := s.verifiedLinkedMerge(ctx, tx, req, repo); err != nil || refusal != "" {
			return err
		}
		marked, err = s.records.MarkPullRequestMergeDependency(ctx, tx, req.Issue, repo, req.PullRequest, githubID)
		return err
	})
	return marked, err
}

func beforeDependencyMerge(issue *record.Issue) bool {
	if issue == nil || issue.Generation == 0 {
		return false
	}
	switch record.StandsAtOf(issue.Phase, issue.Hold) {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Accepting:
		return true
	default:
		return false
	}
}

func linkedMergeRecordRefusal(code string, req LinkedMergeRequest) string {
	switch code {
	case "PULL_REQUEST_NOT_LINKED":
		return fmt.Sprintf("%s has no accepted link to %s#%d", req.Issue, req.Repo, req.PullRequest)
	case "PULL_REQUEST_LINK_UNVERIFIED":
		return fmt.Sprintf("Legion has no open pull request record that verifies %s#%d belongs to %s", req.Repo, req.PullRequest, req.Issue)
	case "HEAD_NOT_RECORDED":
		return fmt.Sprintf("Legion has not recorded head %s for %s#%d", req.Head, req.Repo, req.PullRequest)
	default:
		return fmt.Sprintf("%s must stand in its workflow before merging", req.Issue)
	}
}

func (s *server) linkedMergeRecordFailure(w http.ResponseWriter, r *http.Request, err error) {
	s.logRequestFailure(r, err, "api: read or record a linked merge dependency")
	s.writeFailure(w, r, http.StatusServiceUnavailable, "RECORD_UNAVAILABLE", "could not read or record the linked merge dependency")
}

func (s *server) linkedMergeGitHubFailure(w http.ResponseWriter, r *http.Request, message string, err error) {
	s.logRequestFailure(r, err, "api: "+message)
	s.writeFailure(w, r, http.StatusBadGateway, "GITHUB_LINKED_MERGE", message)
}
