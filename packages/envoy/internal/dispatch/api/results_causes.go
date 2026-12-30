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
	dependencyOnBranch           = "a commit on a branch"
	dependencyHolds              = "a merge a commit holds"
	dependencyDefaultBranch      = "the repository's default branch"
	dependencyCheckRuns          = "a head's check runs"
	dependencyStoredHeads        = "the pull request heads stored at a commit"
	dependencyAttributionRows    = "the stored rows a commit's pull requests are judged by"
	dependencyStore              = "the store of a commit's pull requests"
	dependencyIssueRepository    = "the repository an issue resolves to"
	dependencyIssueHeads         = "the pull request heads of an issue"
	dependencyIssueMerges        = "the merges of an issue"
	dependencyLinkedRepositories = "the repositories an issue links"
	dependencyLanding            = "the landing of a branch"
	dependencyMergedPull         = "a merged pull request"
	dependencyDeploys            = "the current deploys of a repository"
)

var (
	errClaimFailed           = errors.New("another read's read of the commit's pull requests failed, and a failed claim marks it within the claim's span")
	errStoredHeadIncomplete  = errors.New("a pull request head stored at the commit holds an attribution that is incomplete or that no whole read proved")
	errAttributionIncomplete = errors.New("the pull request's attribution is incomplete")
	errRefusedRecently       = errors.New("the pull request's row records a read refused within the span a refusal is believed")
	errStillUnproven         = errors.New("no read of the pull request in this request proved its credit")
	errNoMergeTime           = errors.New("the merged pull request holds no time of merge, and the current rule already read it")
	errNoBaseBranch          = errors.New("the merged pull request names no base branch")
	errNoMergeCommit         = errors.New("GitHub's answer for the merged pull request names no merge commit")
	errRepositoryUnseen      = errors.New("the deployment holds no GitHub App key, so no read of the repository was made")
	errRepositoryReadFailed  = errors.New("the newest read of the repository failed")
)

type heldAnswer[A any] struct {
	answer A
	cause  *readCause
}

func storedHeadsCause(repo, sha string, err error) readCause {
	return readCause{key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha}, err: err}
}

func (c *comparisonReader) unattributedCauses(ctx context.Context, sha string, heads []delivery.StoredHead) []readCause {
	own := delivery.ReadIDOf(ctx)
	var causes []readCause
	for _, head := range heads {
		switch {
		case !head.Unattributed:
		case own != "" && head.Incomplete.By == own:
			if cause, held := c.historyCauses[historyRowKey{repo: strings.ToLower(head.Repo), number: head.Number, head: sha}]; held {
				causes = append(causes, cause)
			} else {
				causes = append(causes, historyReadCause(head.Repo, head.Repo, head.Number, sha, "", "", nil))
			}
		default:
			causes = append(causes, readCause{
				key:     causeKey{dependency: dependencyStoredHeads, repo: head.Repo, commit: sha, number: head.Number},
				err:     earlierReadErr(errStoredHeadIncomplete, head.Incomplete),
				rowRepo: head.Repo,
			})
		}
	}
	return causes
}

func reconcileIncompleteCauses(sha string, stored, fresh []readCause) []readCause {
	if len(stored) == 0 || len(fresh) == 0 {
		return stored
	}
	keyOf := func(cause readCause) historyRowKey {
		repo := cause.rowRepo
		if repo == "" {
			repo = cause.key.repo
		}
		return historyRowKey{repo: strings.ToLower(repo), number: cause.key.number, head: sha}
	}
	current := make(map[historyRowKey]readCause, len(fresh))
	for _, cause := range fresh {
		current[keyOf(cause)] = cause
	}
	for index, cause := range stored {
		if read, held := current[keyOf(cause)]; held {
			stored[index] = read
		}
	}
	return stored
}

func earlierReadErr(err error, read delivery.EarlierRead) error {
	if read == (delivery.EarlierRead{}) {
		return err
	}
	return &delivery.EarlierReadError{Err: err, Read: read}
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

type causeKey struct {
	dependency, issue, repo, commit, branch, merge, base, via string
	objectKind, objectName                                    string
	objectID                                                  int64
	number, attempt                                           int
}

type readCause struct {
	key     causeKey
	err     error
	rowRepo string
}

func causesErr(causes []readCause) error {
	errs := make([]error, len(causes))
	for index, cause := range causes {
		errs[index] = cause.err
	}
	return errors.Join(errs...)
}

type historyRowKey struct {
	repo, head string
	number     int
}

func cutByTheDeadline(causes []readCause) bool {
	return !slices.ContainsFunc(causes, func(cause readCause) bool { return !cutByItsDeadline(cause) })
}

func cutByItsDeadline(cause readCause) bool {
	return delivery.HistoryCut(cause.err)
}

func (c readCause) attrs(checks []string) []any {
	attrs := []any{"dependency", c.key.dependency}
	for _, field := range []struct{ name, value string }{
		{"issue", c.key.issue}, {"repo", c.key.repo}, {"commit", c.key.commit}, {"branch", c.key.branch}, {"merge", c.key.merge},
		{"object_kind", c.key.objectKind}, {"object_name", c.key.objectName},
		{"base", c.key.base}, {"via", c.key.via},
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

type causeFrame struct {
	met []readCause
}

func (f *causeFrame) add(cause readCause) {
	if !slices.ContainsFunc(f.met, func(held readCause) bool { return held.key == cause.key }) {
		f.met = append(f.met, cause)
	}
}

type readCauses struct {
	frames []*causeFrame
	served []servedCause
}

type servedCause struct {
	cause  readCause
	checks []string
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
