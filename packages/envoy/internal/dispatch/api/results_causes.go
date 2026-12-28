package api

import (
	"errors"
	"fmt"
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
	dependencyIssueRepository    = "the repository an issue resolves to"
	dependencyIssueHeads         = "the pull request heads of an issue"
	dependencyIssueMerges        = "the merges of an issue"
	dependencyLinkedRepositories = "the repositories an issue links"
	dependencyLanding            = "the landing of a branch"
	dependencyMergedPull         = "a merged pull request"
	dependencyDeploys            = "the current deploys of a repository"
)

var (
	errStoredHeadIncomplete = errors.New("a pull request head stored at the commit holds an attribution that is incomplete or that no whole read proved")
	errRefused              = errors.New("GitHub refused a read of the pull request")
	errStillUnproven        = errors.New("no read of the pull request has proved its credit")
	errNoMergeTime          = errors.New("the merged pull request holds no time of merge, and the current rule already read it")
	errNoBaseBranch         = errors.New("the stored merged pull request names no base branch")
	errNoMergeCommit        = errors.New("the stored merged pull request names no merge commit")
	errRepositoryUnseen     = errors.New("the deployment holds no GitHub App key, so no read of the repository was made")
	errRepositoryRefused    = errors.New("GitHub refused the App a read of the repository")
	errNotRecorded          = errors.New("no event, result write or history fill has stored the fact")
	errStaleNo              = errors.New("the stored answer that the branch does not hold the commit was compared at a tip the branch has left")
	errStaleRefusal         = errors.New("GitHub refused the read before the branch the refusal rests on moved, so it is to be read again")
	errStoredUnread         = errors.New("a writer's read of the fact failed, and it stored the fact unread")
	errReadBound            = errors.New("a writer stored the fact unread, past its bound of GitHub reads")
)

type heldAnswer[A any] struct {
	answer A
	cause  *readCause
}

type factNotKnown struct {
	reason string
	err    error
}

func (e *factNotKnown) Error() string { return e.err.Error() }

func (e *factNotKnown) Unwrap() error { return e.err }

func notKnownErr(reason string, err error) error {
	return &factNotKnown{reason: reason, err: err}
}

var notKnownOrder = slices.Concat([]string{model.ReasonReadFailed}, refusalReasons(),
	[]string{model.ReasonComparisonBudgetSpent, model.ReasonNotRecorded})

func refusalReasons() []string {
	reasons := make([]string, len(delivery.RefusalKinds))
	for i, kind := range delivery.RefusalKinds {
		reasons[i] = string(kind)
	}
	return reasons
}

func refusedReason(reason string) bool {
	return slices.Contains(delivery.RefusalKinds, delivery.RefusalKind(reason))
}

func reasonOf(causes []readCause) string {
	found := len(notKnownOrder)
	for _, cause := range causes {
		at := 0
		var known *factNotKnown
		if errors.As(cause.err, &known) {
			at = max(slices.Index(notKnownOrder, known.reason), 0)
		}
		found = min(found, at)
	}
	if found == len(notKnownOrder) {
		return ""
	}
	return notKnownOrder[found]
}

func notKnownReason(reason string) bool {
	return slices.Contains(notKnownOrder, reason)
}

// passReason is the pass_stands reason of a check a fact left not known for reason. A refusal
// answers read_failed, as main answers every refusal (repository_unreadable): pass_stands' reason
// is the daemon's contract (the daemon's dispatch.ReadsAsReadFailed takes read_failed as a read to
// wait on, and an empty reason as none), and a deployment with no App key must answer as before
// (TestAKeylessDeploymentAnswersAsBefore). The comparison's own reason names the refusal itself.
func passReason(reason string) string {
	switch reason {
	case model.ReasonNotRecorded:
		return model.PassStandsReasonNotRecorded
	case model.ReasonComparisonBudgetSpent:
		return model.PassStandsReasonComparisonBudgetSpent
	}
	if refusedReason(reason) {
		return ""
	}
	return model.PassStandsReasonReadFailed
}

type missedFact struct {
	fact   delivery.MissingFact
	unread bool
}

func (c *comparisonReader) miss(fact delivery.MissingFact, unread bool) {
	if !c.keyed {
		return
	}
	fact.Repo = strings.ToLower(fact.Repo)
	if !slices.ContainsFunc(c.missing, func(held missedFact) bool { return held.fact == fact }) {
		c.missing = append(c.missing, missedFact{fact: fact, unread: unread})
	}
}

func notRecordedCause(key causeKey, err error) *readCause {
	return &readCause{key: key, err: notKnownErr(model.ReasonNotRecorded, err)}
}

// unreadCause is the cause of a fact a writer left unread. A refusal is named by what GitHub's
// answer proves (delivery.EarlierRead.Refusal), which the fact's home stores beside it.
func unreadCause(key causeKey, unread delivery.EarlierRead) *readCause {
	if unread.Reason == delivery.ReadRefused {
		refusal := fmt.Errorf("%w: %s", delivery.ErrFactRefused, unread.Cause)
		return &readCause{key: key, err: notKnownErr(string(unread.Refusal), earlierReadErr(refusal, unread))}
	}
	if unread.Reason == delivery.UnreadReadBound {
		return &readCause{key: key, err: notKnownErr(model.ReasonNotRecorded, &delivery.EarlierReadError{Err: errReadBound, Read: unread})}
	}
	return &readCause{key: key, err: notKnownErr(model.ReasonReadFailed, &delivery.EarlierReadError{Err: errStoredUnread, Read: unread})}
}

func (c *comparisonReader) notRecorded(key causeKey, fact delivery.MissingFact, err error) *readCause {
	c.miss(fact, false)
	return notRecordedCause(key, err)
}

func (c *comparisonReader) storedUnread(key causeKey, fact delivery.MissingFact, unread delivery.EarlierRead) *readCause {
	if unread.Reason != delivery.ReadRefused {
		c.miss(fact, true)
	}
	return unreadCause(key, unread)
}

func storedHeadsCause(repo, sha string, err error) readCause {
	return readCause{key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha}, err: err}
}

func (c *comparisonReader) unattributedCauses(sha string, heads []delivery.StoredHead) []readCause {
	var causes []readCause
	for _, head := range heads {
		if !head.Unattributed {
			continue
		}
		key := causeKey{dependency: dependencyStoredHeads, repo: head.Repo, commit: sha, number: head.Number}
		causes = append(causes, *c.pullCause(key, head.Repo, head.Number, head.Incomplete, errStoredHeadIncomplete))
	}
	return causes
}

func (c *comparisonReader) pullCause(key causeKey, repo string, number int, stamp delivery.EarlierRead, err error) *readCause {
	if c.keyed && stamp.Reason != delivery.ReadRefused {
		c.miss(delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: repo, Number: number}, stamp != (delivery.EarlierRead{}))
	}
	return c.unlistedPullCause(key, stamp, err)
}

// unlistedPullCause is pullCause's cause without listing the pull request among the facts the answer
// rests on, for a pull request a read names though no answer of it could change the answer.
func (c *comparisonReader) unlistedPullCause(key causeKey, stamp delivery.EarlierRead, err error) *readCause {
	switch {
	case stamp.Reason == delivery.ReadRefused:
		return unreadCause(key, stamp)
	case !c.keyed:
		return &readCause{key: key, err: earlierReadErr(err, stamp)}
	case stamp != (delivery.EarlierRead{}):
		return &readCause{key: key, err: notKnownErr(model.ReasonReadFailed, earlierReadErr(err, stamp))}
	}
	return notRecordedCause(key, err)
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
	key causeKey
	err error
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
