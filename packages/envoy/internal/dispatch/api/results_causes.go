package api

import (
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_causes.go holds what a results read says of each read of its own that failed: the cause
// (readCause) a check it answers not known rests on. Each place a read fails keeps its cause beside
// the answer it gives, in the memo entry the answer is kept in, and hands it to the read's open
// capture frames (met); answer captures what its check met, and where the check reads not known, a
// result unknown, its pass unknown or its CI unread, it serves each cause it met. Once every check
// is answered the read writes one line per cause it served (writeCauses), at Info, through its own
// logger, which names the request's log_id (comparisonReader.log), with the checks the cause
// served. So each not-known answer names its causes, and a cause is named once per request,
// whatever the number of checks it serves: two requests at once write two sets of lines, each
// under its own log_id.

// resultsCauseMessage is the line a results read writes of a cause it served (writeCauses).
const resultsCauseMessage = "dispatch: a results read answers not known for a read that failed"

// The dependencies a cause names (causeKey.dependency): GitHub's reads by the names of the key
// table (results_dependency_keys_test.go), and Dispatch's own reads in the same form.
const (
	dependencyCommitPulls        = "a commit's pull requests"
	dependencyPull               = "a pull request"
	dependencyHistory            = "a pull request's history"
	dependencyOnBranch           = "a commit on a branch"
	dependencyHolds              = "a merge a commit holds"
	dependencyDefaultBranch      = "the repository's default branch"
	dependencyCheckRuns          = "a head's check runs"
	dependencyStoredHeads        = "the pull request heads stored at a commit"
	dependencyStore              = "the store of a commit's pull requests"
	dependencyIssueRepository    = "the repository an issue resolves to"
	dependencyIssueHeads         = "the pull request heads of an issue"
	dependencyIssueMerges        = "the merges of an issue"
	dependencyLinkedRepositories = "the repositories an issue links"
	dependencyLanding            = "the landing of a branch"
	dependencyMergedPull         = "a merged pull request"
	dependencyDeploys            = "the current deploys of a repository"
)

// The errors of a cause no read of this request failed with, where an answer it believes says no
// read could answer: the failure is an earlier read's, whose identity and error that read's own
// lines name.
var (
	errClaimFailed           = errors.New("another read's ask of GitHub for the commit's pull requests failed within its claim's span")
	errStoredHeadIncomplete  = errors.New("a pull request head stored at the commit has an attribution a read left incomplete")
	errAttributionIncomplete = errors.New("the pull request's attribution is incomplete")
	errRefusedForGood        = errors.New("GitHub refused the pull request's whole history for good within the span a refusal is believed")
	errStillUnproven         = errors.New("the read of the pull request did not prove its credit")
	errNoMergeTime           = errors.New("the merged pull request holds no time of merge, and the current rule already read it")
	errNoBaseBranch          = errors.New("the merged pull request names no base branch")
	errNoMergeCommit         = errors.New("GitHub's answer for the merged pull request names no merge commit")
	errRepositoryUnseen      = errors.New("the App cannot read the repository")
	errRepositoryReadFailed  = errors.New("the newest read of the repository failed")
)

// heldAnswer is an answer a read keeps of GitHub (holds, onBranch), with the cause it is no verdict
// for, nil where it is one.
type heldAnswer[A any] struct {
	answer A
	cause  *readCause
}

// storedHeadsCause is the cause of the read of the pull request heads stored at sha of repo.
func storedHeadsCause(repo, sha string, err error) readCause {
	return readCause{key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha}, err: err}
}

// checkNotKnown is whether a read answered check not known: its pass unknown, a result's commit
// unknown, or its CI unread.
func checkNotKnown(check displaymodel.CheckBlock) bool {
	if check.PassStands.Answer == model.PassStandsUnknown || check.CI != nil && check.CI.State == model.CIStateUnread {
		return true
	}
	return slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CommitStands != nil && result.CommitStands.Answer == model.CommitUnknown
	})
}

// causeKey is what a cause is of: the dependency and, of the repository, commit, number, branch,
// merge and issue, those that name the read, empty where they do not. One request names a key once.
type causeKey struct {
	dependency, issue, repo, commit, branch, merge string
	number                                         int
}

// readCause is one read that failed: its key and the error it failed with.
type readCause struct {
	key causeKey
	err error
}

// attrs is the cause's line's fields after the log_id its logger names: the dependency, each key
// field that names the read, the checks it served and the error.
func (c readCause) attrs(checks []string) []any {
	attrs := []any{"dependency", c.key.dependency}
	for _, field := range []struct{ name, value string }{
		{"issue", c.key.issue}, {"repo", c.key.repo}, {"commit", c.key.commit}, {"branch", c.key.branch}, {"merge", c.key.merge},
	} {
		if field.value != "" {
			attrs = append(attrs, field.name, field.value)
		}
	}
	if c.key.number != 0 {
		attrs = append(attrs, "number", c.key.number)
	}
	return append(attrs, "checks", checks, "error", c.err)
}

// causeFrame is the causes one capture met (comparisonReader.capture), each once.
type causeFrame struct {
	met []readCause
}

func (f *causeFrame) add(cause readCause) {
	if !slices.ContainsFunc(f.met, func(held readCause) bool { return held.key == cause.key }) {
		f.met = append(f.met, cause)
	}
}

// readCauses is a read's causes: its open capture frames, innermost last, and each cause it served
// with the checks it served, in the order first served. The reader's maps and its causes are its
// serial walk's alone, so nothing here takes a lock.
type readCauses struct {
	frames []*causeFrame
	served []servedCause
}

// servedCause is one cause a read served, and the block ids of the checks it served.
type servedCause struct {
	cause  readCause
	checks []string
}

// met hands causes to every open capture frame, so a memo's fill captures what it met and every
// capture around it does too.
func (c *comparisonReader) met(causes ...readCause) {
	for _, frame := range c.causes.frames {
		for _, cause := range causes {
			frame.add(cause)
		}
	}
}

// capture runs compute in a capture frame of its own and answers the causes compute met, which the
// frames around it met as well.
func (c *comparisonReader) capture(compute func()) []readCause {
	frame := &causeFrame{}
	c.causes.frames = append(c.causes.frames, frame)
	defer func() { c.causes.frames = c.causes.frames[:len(c.causes.frames)-1] }()
	compute()
	return frame.met
}

// serve records that causes are behind check's not-known answer.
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

// writeCauses writes one line at Info for each cause the read served, through the read's logger.
func (c *comparisonReader) writeCauses() {
	for _, served := range c.causes.served {
		c.log.Info(resultsCauseMessage, served.cause.attrs(served.checks)...)
	}
}
