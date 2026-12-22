package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	errPullNotRecorded        = errors.New("the linked pull request has not been recorded")
	errCommitPullsNotRecorded = errors.New("the pull requests of this commit have not been recorded")
)

// learnStored adds the causes of incomplete pull-request evidence without
// discovering or repairing it during a results GET. An explicitly linked pull
// request may matter even when no result names its head.
func (c *comparisonReader) learnStored(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != noCommitNamed {
		return
	}
	c.learnPartBranches(checks)
	if c.gateHeads != nil {
		return
	}

	type issueCommits struct {
		byRepo map[string][]string
		seen   map[[2]string]struct{}
	}
	issues := make(map[string]*issueCommits)
	var shas []string
	for _, check := range checks {
		coverage := issues[check.IssueKey]
		if coverage == nil {
			coverage = &issueCommits{byRepo: make(map[string][]string), seen: make(map[[2]string]struct{})}
			issues[check.IssueKey] = coverage
		}
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		for _, result := range check.Results {
			repo := result.CommitRepo
			if repo == nil {
				repo, _ = c.repositoryOf(ctx, check.IssueKey)
			}
			if repo == nil || *repo == "" {
				continue
			}
			key := [2]string{strings.ToLower(*repo), result.CommitSHA}
			if _, seen := coverage.seen[key]; seen {
				continue
			}
			coverage.seen[key] = struct{}{}
			coverage.byRepo[key[0]] = append(coverage.byRepo[key[0]], key[1])
			shas = append(shas, key[1])
		}
	}

	q := c.server.deps.Store.Pool
	var answered map[[2]string]struct{}
	var answeredErr error
	var failed map[[2]string]delivery.EarlierRead
	var failedErr error
	if len(shas) > 0 {
		answered, answeredErr = delivery.ResultsAnsweredCommitPulls(ctx, q, shas, c.server.resultsNow())
		failed, failedErr = delivery.ResultsCommitPullFailures(ctx, q, shas)
	}
	for issue, coverage := range issues {
		links, err := delivery.UnrecordedPullRequestLinks(ctx, q, issue)
		if err != nil {
			c.discoveryFailed(issue, "", readCause{key: causeKey{dependency: dependencyStoredHeads, issue: issue}, err: err})
		}
		for _, pull := range links {
			c.discoveryFailed(issue, pull.Repo, readCause{
				key: causeKey{dependency: dependencyStoredHeads, repo: pull.Repo, number: pull.Number},
				err: errPullNotRecorded,
			})
		}
		for repo, commits := range coverage.byRepo {
			heads, err := delivery.HeadsStoredAt(ctx, q, repo, commits, issue, delivery.HeadAnswers{})
			if err != nil {
				c.discoveryFailed(issue, repo, storedHeadsCause(repo, "", err))
				continue
			}
			for _, sha := range commits {
				if prior, found := failed[[2]string{repo, sha}]; found {
					c.discoveryFailed(issue, repo, readCause{
						key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha},
						err: earlierReadErr(errCommitPullsNotRecorded, prior),
					})
					continue
				}
				if failedErr != nil {
					c.discoveryFailed(issue, repo, storedHeadsCause(repo, sha, failedErr))
					continue
				}
				if recorded := heads[sha]; len(recorded) > 0 {
					if slices.ContainsFunc(recorded, storedUnattributed) {
						c.discoveryFailed(issue, repo, unattributedCauses(repo, sha, recorded)...)
					}
					continue
				}
				if _, found := answered[[2]string{repo, sha}]; !found {
					cause := errCommitPullsNotRecorded
					if answeredErr != nil {
						cause = answeredErr
					}
					c.discoveryFailed(issue, repo, storedHeadsCause(repo, sha, cause))
				}
			}
		}
	}
}

// prefetchStoredBranches batches the branch answers for one check's already
// selected bases. A linked result that uses a different basis is resolved
// lazily from the same store, never from GitHub.
func (c *comparisonReader) prefetchStoredBranches(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	if len(check.Results) == 0 {
		return
	}
	for _, basis := range compared.bases {
		if basis.Kind != model.CheckBasisBranch || basis.Branch == "" {
			continue
		}
		repo := basis.Repo
		if repo == "" {
			if own, _ := c.repositoryOf(ctx, check.IssueKey); own != nil {
				repo = *own
			}
		}
		if repo == "" {
			continue
		}
		var shas []string
		for _, result := range check.Results {
			if result.CommitRepo != nil && !strings.EqualFold(*result.CommitRepo, repo) {
				continue
			}
			if _, found := c.commits[[3]string{repo, basis.Branch, result.CommitSHA}]; !found {
				shas = append(shas, result.CommitSHA)
			}
		}
		c.readStoredBranches(ctx, repo, basis.Branch, shas)
	}
}

func (c *comparisonReader) readStoredBranches(ctx context.Context, repo, branch string, shas []string) {
	if len(shas) == 0 {
		return
	}
	answers, err := delivery.ResultsBranchAnswers(c.server.resultsReadOn(ctx, dependencyOnBranch), c.server.deps.Store.Pool, repo, branch, shas)
	for _, sha := range shas {
		held := heldAnswer[delivery.BranchAnswer]{answer: answers[sha]}
		if held.answer == delivery.BranchUnknown {
			cause := err
			if cause == nil {
				cause = delivery.ErrResultsBranchNotRecorded
			}
			held.cause = &readCause{key: causeKey{dependency: dependencyOnBranch, repo: repo, branch: branch, commit: sha}, err: cause}
		}
		c.commits[[3]string{repo, branch, sha}] = held
	}
}

// prepareResultBranches runs before the result transaction. A result can be
// recorded before any merge exists; that merge's intake then creates the pair.
func (s *server) prepareResultBranches(ctx context.Context, issueKey, when string, own, linked *string, sha string) error {
	if when != checkWhenAfterMerge && when != checkWhenDefaultBranch {
		return nil
	}
	repo := own
	if linked != nil {
		repo = linked
	}
	if repo == nil || s.deps.GitHub == nil {
		return nil
	}
	ctx, cancel := s.clock().WithTimeoutCause(ctx, s.gitHubDeadline(), errResultsGitHubDeadline)
	defer cancel()
	pool := s.deps.Store.Pool
	var pulls []delivery.MergedPullRequest
	var err error
	if linked != nil {
		pulls, err = s.deps.Attributor.MergeIn(ctx, pool, issueKey, *repo, delivery.HeadAnswers{})
	} else {
		pulls, err = s.deps.Attributor.MergeOfIssue(ctx, pool, issueKey, delivery.HeadAnswers{})
	}
	if err != nil {
		return linkedReadRefusal(*repo, sha, err)
	}
	if when == checkWhenAfterMerge && len(pulls) == 0 {
		return nil
	}
	observed := s.resultsNow()
	branch, read, err := delivery.ResultsDefaultBranch(ctx, pool, *repo)
	if read != delivery.RepositoryReadable {
		branch, read, err = s.branches.DefaultBranchOf(ctx, s.deps.GitHub, *repo, observed)
		if err != nil || read != delivery.RepositoryReadable || branch == "" {
			if err == nil {
				err = delivery.ErrResultsBranchNotRecorded
			}
			return linkedReadRefusal(*repo, sha, err)
		}
		if err := delivery.RecordResultsDefaultBranch(ctx, pool, *repo, branch, observed); err != nil {
			return linkedReadRefusal(*repo, sha, err)
		}
	}
	if err := delivery.PrepareResultsBranchAnswer(ctx, pool, s.deps.GitHub, *repo, branch, sha); err != nil {
		return linkedReadRefusal(*repo, sha, err)
	}
	if len(pulls) > 0 {
		newest := pulls[0]
		if newest.MergeCommitSHA == "" {
			return linkedReadRefusal(*repo, sha, errNoMergeCommit)
		}
		if newest.BaseRef != "" && newest.BaseRef != branch && when == checkWhenAfterMerge {
			if err := delivery.PrepareResultsBranchAnswer(ctx, pool, s.deps.GitHub, *repo, newest.BaseRef, sha); err != nil {
				return linkedReadRefusal(*repo, sha, err)
			}
		}
		if sha != newest.MergeCommitSHA {
			if _, err := s.branches.CommitHolds(ctx, pool, s.deps.GitHub, *repo, sha, newest.MergeCommitSHA, observed); err != nil {
				return linkedReadRefusal(*repo, sha, err)
			}
		}
	}
	return nil
}
