package api

import (
	"context"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_causes.go holds a results read's causes (readCause). answer serves a check the causes its
// answer met (met, capture) and those deriveCIResults kept for the check's CI (ciCauses), where
// restsOnNotKnownRead holds for the check. Once every check is answered the read writes one line
// per cause it served (writeCauses), at Info, through its own logger (resultsLog), with the checks
// the cause served. A cause that rests on an earlier read names that read where the claim, the hold
// or the row it believes holds that read's stamp, or where the answer it believes came from another
// read's fetch it joined (commitPullFlight), as earlierReadErr records it: its moment and its error,
// and its id where that read named one.

// resultsCauseMessage is the line a results read writes of a cause it served (writeCauses).
const resultsCauseMessage = "dispatch: a results read could not learn a fact its answer rests on"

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

// The errors of a cause no read of this request failed with: an answer it believes, a stored row or
// an answer GitHub gave leaves nothing to answer with, or the deployment holds no GitHub App key.
// Where that answer is an earlier read's failure, the cause names that read where the claim, the
// hold or the stored row holds its stamp, or where the answer came from that read's fetch this read
// joined (earlierReadErr).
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

// unattributedCauses is the cause of each of heads, the rows stored at sha of repo, that is
// unattributed for the asking issue (delivery.StoredHead.Unattributed), by its number, naming the
// read whose write left its attribution incomplete where the row holds that read's stamp. A row
// whose stamp names the read ctx carries (delivery.ReadIDOf), as one another read stored from a
// fetch it joined of this read's does, is no earlier read's: its cause is this read's own history
// read of the pull request (historyCause). None means no row stored there is unattributed.
func (c *comparisonReader) unattributedCauses(ctx context.Context, repo, sha string, heads []delivery.StoredHead) []readCause {
	own := delivery.ReadIDOf(ctx)
	var causes []readCause
	for _, head := range heads {
		switch {
		case !head.Unattributed:
		case own != "" && head.Incomplete.By == own:
			causes = append(causes, c.historyCause(repo, head.Number, delivery.EarlierRead{}))
		default:
			causes = append(causes, readCause{
				key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha, number: head.Number},
				err: earlierReadErr(errStoredHeadIncomplete, head.Incomplete),
			})
		}
	}
	return causes
}

// earlierReadErr is err, the cause of an answer that rests on read, an earlier read's failure, as
// the error naming that read (delivery.EarlierReadError), and err alone where nothing names it.
func earlierReadErr(err error, read delivery.EarlierRead) error {
	if read == (delivery.EarlierRead{}) {
		return err
	}
	return &delivery.EarlierReadError{Err: err, Read: read}
}

// restsOnNotKnownRead is whether the answer of check reads not known somewhere: its pass unknown,
// for any reason, its CI unread, a subject unknown for read_failed or with its CI unread, or a
// result's commit unknown.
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

// causeKey is what a cause is of: the dependency and, of the repository, commit, number, branch,
// merge and issue, those that name the read, empty where they do not. One request names a key once.
type causeKey struct {
	dependency, issue, repo, commit, branch, merge string
	number                                         int
}

// readCause is one cause of a not-known answer, a read that failed or an answer it believes that
// leaves nothing to answer with, by its key and its error.
type readCause struct {
	key causeKey
	err error
}

// causesErr is the errors of causes as one, which a claim the causes failed keeps as its holder's
// cause (delivery.CommitPullReads.Fail), for a read its failed mark refuses to name.
func causesErr(causes []readCause) error {
	errs := make([]error, len(causes))
	for index, cause := range causes {
		errs[index] = cause.err
	}
	return errors.Join(errs...)
}

// cutByTheDeadline is whether every read behind causes ended with nothing learned
// (cutByItsDeadline), true for none.
func cutByTheDeadline(causes []readCause) bool {
	return !slices.ContainsFunc(causes, func(cause readCause) bool { return !cutByItsDeadline(cause) })
}

// cutByItsDeadline is whether the read behind cause ended with nothing learned: the read's own
// GitHub deadline cut it (errResultsGitHubDeadline), or it met a history at GitHub's cap that it
// did not get for a reason that says nothing of the history, such as a load not done for it
// (delivery.HistoryNotReadYet).
func cutByItsDeadline(cause readCause) bool {
	return errors.Is(cause.err, errResultsGitHubDeadline) || delivery.HistoryNotReadYet(cause.err)
}

// attrs is the cause's line's fields after the log_id its logger names: the dependency, each key
// field that names the read, the checks it served and the error, and where the error rests on an
// earlier read's failure (delivery.EarlierReadError), that read: its id where it names one
// (earlier_log_id), its moment where it names one (earlier_at) and its error (earlier_error).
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
	attrs = append(attrs, "checks", checks, "error", c.err)
	var earlier *delivery.EarlierReadError
	if !errors.As(c.err, &earlier) {
		return attrs
	}
	if earlier.Read.By != "" {
		attrs = append(attrs, "earlier_log_id", earlier.Read.By)
	}
	if !earlier.Read.At.IsZero() {
		attrs = append(attrs, "earlier_at", earlier.Read.At)
	}
	return append(attrs, "earlier_error", earlier.Read.Cause)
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
