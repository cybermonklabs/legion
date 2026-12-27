package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const resultsCauseMessage = "dispatch: a results read could not learn a fact its answer rests on"

const (
	dependencyCommitPulls        = "a commit's pull requests"
	dependencyPull               = "a pull request"
	dependencyHistory            = "a pull request's history"
	dependencyStoredHeads        = "the pull request heads stored at a commit"
	dependencyStore              = "the store of a commit's pull requests"
	dependencyDefaultBranch      = "the repository's default branch"
	dependencyOnBranch           = "a commit on a branch"
	dependencyHolds              = "a merge a commit holds"
	dependencyCheckRuns          = "a head's check runs"
	dependencyListenerRecord     = "the listener's CI record of a head"
	dependencyCIRecord           = "Dispatch's CI record of a head"
	dependencyCIMaps             = "the CI checks maps of the read's repositories"
	dependencyIssueRepository    = "the repository an issue resolves to"
	dependencyIssueHeads         = "the pull request heads of an issue"
	dependencyIssueMerges        = "the merges of an issue"
	dependencyLinkedRepositories = "the repositories an issue links"
	dependencyLanding            = "the landing of a branch"
	dependencyMergedPull         = "a merged pull request"
	dependencyDeploys            = "the current deploys of a repository"
)

var (
	errClaimFailed          = errors.New("another read's read of the commit's pull requests failed, and a failed claim marks it within the claim's span")
	errRepositoryUnseen     = errors.New("the deployment holds no GitHub App key, so no read of the repository was made")
	errRepositoryReadFailed = errors.New("the newest read of the repository failed")
	errStoredHeadIncomplete = errors.New("a pull request head stored at the commit holds an incomplete attribution")
	errNoMergeTime          = errors.New("the merged pull request holds no time of merge, and the current rule already read it")
	errNoBaseBranch         = errors.New("the merged pull request names no base branch")
	errNoMergeCommit        = errors.New("GitHub's answer for the merged pull request names no merge commit")
)

type heldAnswer[A any] struct {
	answer A
	cause  *readCause
}

func (c *comparisonReader) ciFailed(check string, causes ...readCause) {
	if len(causes) == 0 {
		return
	}
	if c.ciCauses == nil {
		c.ciCauses = map[string][]readCause{}
	}
	c.ciCauses[check] = append(c.ciCauses[check], causes...)
}

type causeKey struct {
	dependency, issue, repo, commit, branch, merge string
	objectKind, objectName                         string
	objectID                                       int64
	number, attempt                                int
}

type readCause struct {
	key causeKey
	err error
}

func (c readCause) attrs(checks []string) []any {
	attrs := []any{"dependency", c.key.dependency}
	for _, field := range []struct{ name, value string }{
		{"issue", c.key.issue}, {"repo", c.key.repo}, {"commit", c.key.commit}, {"branch", c.key.branch}, {"merge", c.key.merge},
		{"object_kind", c.key.objectKind}, {"object_name", c.key.objectName},
	} {
		if field.value != "" {
			attrs = append(attrs, field.name, field.value)
		}
	}
	if c.key.number != 0 {
		attrs = append(attrs, "number", c.key.number)
	}
	if c.key.objectKind != "" || c.key.objectID != 0 {
		attrs = append(attrs, "object_id", c.key.objectID)
	}
	if c.key.attempt != 0 {
		attrs = append(attrs, "attempt", c.key.attempt)
	}
	attrs = append(attrs, "checks", checks, "error", c.err)
	var earlier *delivery.EarlierReadError
	if !errors.As(c.err, &earlier) {
		return attrs
	}
	if earlier.Read.By != "" {
		attrs = append(attrs, "earlier_log_id", earlier.Read.By)
	}
	return append(attrs, "earlier_at", earlier.Read.At, "earlier_error", earlier.Read.Cause)
}

type commitPullsVerdict struct {
	cut, failed, deadlineFailed bool
	failing                     error
}

func judgeCommitPulls(ctx context.Context, sha, issue string, pulls delivery.CommitPulls, readErr error) commitPullsVerdict {
	verdict := commitPullsVerdict{cut: cutByTheDeadline(ctx, pulls, readErr)}
	if readErr != nil {
		verdict.failed, verdict.deadlineFailed, verdict.failing = true, delivery.CutByGitHubDeadline(ctx, readErr), readErr
		return verdict
	}
	verdict.deadlineFailed = true
	for _, head := range pulls.Heads {
		if !unattributedPastHead(head, sha, issue) {
			continue
		}
		verdict.failed = true
		index := slices.IndexFunc(pulls.Failures, func(failure delivery.PullRequestReadFailure) bool {
			return failure.Number == head.Number && strings.EqualFold(failure.Repo, head.Repo)
		})
		if index < 0 {
			verdict.deadlineFailed = false
			continue
		}
		verdict.deadlineFailed = verdict.deadlineFailed && pulls.Failures[index].CutByDeadline
		if verdict.failing == nil {
			verdict.failing = pulls.Failures[index].Err
		}
	}
	verdict.deadlineFailed = verdict.failed && verdict.deadlineFailed
	return verdict
}

func cutByTheDeadline(ctx context.Context, pulls delivery.CommitPulls, readErr error) bool {
	return delivery.CutByGitHubDeadline(ctx, readErr) || slices.ContainsFunc(pulls.Failures, func(failure delivery.PullRequestReadFailure) bool {
		return failure.CutByDeadline
	})
}

type causeFrame struct {
	met []readCause
}

func (f *causeFrame) add(cause readCause) {
	if !slices.ContainsFunc(f.met, func(held readCause) bool { return held.key == cause.key }) {
		f.met = append(f.met, cause)
	}
}

type servedCause struct {
	cause  readCause
	checks []string
}

type readCauses struct {
	frames []*causeFrame
	served []servedCause
}

func (c *comparisonReader) met(causes ...readCause) {
	for _, frame := range c.causes.frames {
		for _, cause := range causes {
			frame.add(cause)
		}
	}
}

func (c *comparisonReader) capture(compute func()) []readCause {
	frame := &causeFrame{}
	c.causes.frames = append(c.causes.frames, frame)
	defer func() { c.causes.frames = c.causes.frames[:len(c.causes.frames)-1] }()
	compute()
	return frame.met
}

func (c *comparisonReader) serve(causes []readCause, check string) {
	for _, cause := range causes {
		index := slices.IndexFunc(c.causes.served, func(held servedCause) bool { return held.cause.key == cause.key })
		if index < 0 {
			c.causes.served = append(c.causes.served, servedCause{cause: cause})
			index = len(c.causes.served) - 1
		}
		if served := &c.causes.served[index]; !slices.Contains(served.checks, check) {
			served.checks = append(served.checks, check)
		}
	}
}

func (c *comparisonReader) writeCauses() {
	for _, served := range c.causes.served {
		c.log.Info(resultsCauseMessage, served.cause.attrs(served.checks)...)
	}
}

func restsOnNotKnownRead(check displaymodel.CheckBlock) bool {
	unread := func(ci *model.CheckCI) bool { return ci != nil && ci.State == model.CIStateUnread }
	if check.PassStands.Answer == model.PassStandsUnknown || unread(check.CI) {
		return true
	}
	if slices.ContainsFunc(check.PassStands.Subjects, func(subject model.PassStandsSubject) bool {
		return unread(subject.CI) || subject.Answer == model.PassStandsUnknown && subject.Reason == model.PassSubjectReasonReadFailed
	}) {
		return true
	}
	return slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CommitStands != nil && result.CommitStands.Answer == model.CommitUnknown
	})
}
