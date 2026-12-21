package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// check_states_ci.go is the check states settler's reads of CI evidence, and never GitHub: the
// listener's record of each head in its CI bucket for a check a CI job proves (checkStatesCIAt),
// read through delivery.CIRecords, a cistore.Reader opened WithSettlerLookup; and the reports CI
// stored at the head for a check a Bazel target proves (checkStatesTargetsAt). It is the one file
// of the settler that names cistore's types, so the record's read can move to another copy of the
// record by a change of this file alone.

// checkStateHead is one subject the settler reads CI at: a commit (sha) of one repository (repo,
// `owner/name`), the checks to read there, each with the results recorded against it (validCICheck
// reads them), and each pull request of that repository whose head the commit is or was
// (pullRequests). The settler chooses the checks: a check whose `ci_repo` names another repository
// is no check of this subject's CI (R3).
type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
}

// checkStatePullRequest is one pull request at a subject's commit: its number, and isFormer, which
// says the commit is a former head of it, where false says the commit is its current open head.
// At a commit two pull requests share, the commit can be a former head of one and the current head
// of the other, so each carries its own.
type checkStatePullRequest struct {
	number   int
	isFormer bool
}

// checkStateCI is the read of one check CI proves at one subject: ci, its `ci` member as the
// results route writes one (ciAnswerOf, ciUnconcluded), and result, the result its run derived,
// nil unless the run passed or failed there. The derived result counts at the subject's commit as
// the results route's does (deriveCIResults), and its role is ciResultRole, so a pass is a yes of
// the role `ci`.
type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
}

// ciExpiry is when the records a read of a subject found leave the CI bucket, by pull request
// (byPR): one entry for each pull request whose read answered a record, or an overflow, and none
// for one the bucket holds no record of. Each pull request's records are keyed by its own number,
// so two pull requests at one commit expire apart.
type ciExpiry struct {
	byPR map[int]prExpiry
}

// prExpiry is when one pull request's records at a subject's commit leave the bucket: earliest,
// when the first of its keys does, and latest, when the last does, both zero where the bucket has
// no MaxAge (cistore.State.ExpiresAt and LastExpiresAt, or the same of a cistore.OverflowError);
// multiKey, whether it holds more than one key there; and isFormer, the pull request's own
// checkStatePullRequest.isFormer.
type prExpiry struct {
	earliest, latest   time.Time
	multiKey, isFormer bool
}

// checkStatesCIAt reads the CI of head's checks a CI job proves from the listener's record of
// head, and answers each one's read by block id, the bucket's expiry of the records it read
// (ciExpiry), and the read's error. Such a check is one validCICheck takes (it carries `ci_check`,
// keeps the rules of such a check and holds no recorded result) that names a job; a check that
// names a Bazel target is read from the reports CI stored instead (checkStatesTargetsAt), and
// every other check is an ordinary one and has no entry. Its run is the one its `ci_check` names,
// trimmed (docs.CheckAttributesOfBlock), looked up in the record under the key the listener writes
// that name under (contracts.CheckNameKey).
//
// It reads each pull request's record of head once (delivery.CIRecords.Head), in head's own
// repository, and writes nothing. The records of every pull request at the commit are folded into
// one (cistore.MergeStates), which answers the same in any order they are read in. A head with no
// such check reads nothing. The answers are these:
//
//   - A read that failed (the bus did not answer, a record does not decode, or names another head)
//     makes each check unread for the case read_failed, and the error is the read's: the settle
//     tries again (ciReadSettles).
//   - A record that overflowed (*cistore.OverflowError) makes each check unread for read_failed,
//     and the error is that overflow, which no read mends: the settle settles (ciReadSettles), and
//     ciExpiry carries the overflow's expiry, after which the keys beside it answer alone.
//   - No record of any pull request makes each check unread for read_failed, at a current head
//     and at a former head alike, with no error. So does a nil records, a process that runs with
//     no CI bucket (NATS off).
//   - Otherwise each check is read from its run as the results route reads one (ciAnswerOf): no
//     run of its name is absent, and so is a run of ci-ok's that started at or after
//     contracts.CIOKEvidenceEnd, by the start the record holds or, where it holds none, the time
//     it observed the run (recordedStart), or at no time that reads, unless the record keeps a
//     run of its name from before that instant beside it (cistore's Check.BeforeCIOKEnd), which
//     then decides; a run that has not concluded is not_completed,
//     success passes, neutral, skipped and cancelled prove nothing, and every other conclusion
//     fails, with GitHub's word as the case where the event's cases list it, and failure where
//     they do not.
//
// Where a read failed, ciExpiry still carries each pull request whose read answered before or
// after it.
func checkStatesCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, error) {
	type provedCheck struct {
		check displaymodel.CheckBlock
		name  string
	}
	var proved []provedCheck
	for _, check := range head.checks {
		if !validCICheck(check, len(check.Results) > 0) {
			continue
		}
		if name := docs.CheckAttributesOfBlock(check).CICheck; name != "" {
			proved = append(proved, provedCheck{check: check, name: name})
		}
	}
	if len(proved) == 0 {
		return nil, ciExpiry{}, nil
	}
	// The settler publishes no pull-request body line, so the `ci` lines are written with no
	// words kept (lineWords{} keeps no word that holds punctuation), and the database is not read
	// for them.
	words := lineWords{}
	at := head.newest()
	numbers := make([]string, 0, len(head.pullRequests))
	for _, pr := range head.pullRequests {
		numbers = append(numbers, "#"+strconv.Itoa(pr.number))
	}
	subject := head.repo
	if len(numbers) > 0 {
		subject += " " + joinAnd(numbers)
	}
	unread := func(detail string) map[string]checkStateCI {
		answers := make(map[string]checkStateCI, len(proved))
		for _, p := range proved {
			answers[p.check.BlockID] = checkStateCI{ci: ciUnconcluded(p.check, p.name, &at, model.CIStateUnread, ciCaseReadFailed,
				text.HeadRunes(detail, ciUnreadDetailRunes), words)}
		}
		return answers
	}
	expiry := ciExpiry{byPR: map[int]prExpiry{}}
	owner, name, named := strings.Cut(head.repo, "/")
	if !named {
		err := fmt.Errorf("the repository %q names no owner", head.repo)
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, err)), expiry, err
	}
	if records == nil {
		return unread(fmt.Sprintf("Dispatch runs with no CI bucket, so it holds no record of %s at %s.", subject, head.sha)), expiry, nil
	}
	var states []cistore.State
	var failed, overflowed error
	for _, pr := range head.pullRequests {
		state, held, err := records.Head(ctx, owner, name, strconv.Itoa(pr.number), head.sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			expiry.byPR[pr.number] = prExpiry{earliest: overflow.ExpiresAt, latest: overflow.LastExpiresAt,
				multiKey: overflow.MultiKey, isFormer: pr.isFormer}
			if overflowed == nil {
				overflowed = err
			}
		case err != nil:
			if failed == nil {
				failed = err
			}
		case held:
			expiry.byPR[pr.number] = prExpiry{earliest: state.ExpiresAt, latest: state.LastExpiresAt,
				multiKey: state.MultiKey, isFormer: pr.isFormer}
			states = append(states, state)
		}
	}
	switch {
	case failed != nil:
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, failed)), expiry, failed
	case overflowed != nil:
		return unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", subject, head.sha)), expiry, overflowed
	case len(states) == 0:
		return unread(fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.sha)), expiry, nil
	}
	record := cistore.MergeStates(states...)
	answers := make(map[string]checkStateCI, len(proved))
	for _, p := range proved {
		var run *ciRun
		if check, held := record.Checks[contracts.CheckNameKey(p.name)]; held {
			run = &ciRun{id: int64(check.CheckRunID), name: p.name, status: check.Status, conclusion: check.Conclusion, htmlURL: check.URL}
			observed, _ := time.Parse(time.RFC3339, check.ObservedAt)
			if run.status == ciRunCompleted {
				run.completedAt = observed
			}
			// The run's start decides whether a run of ci-ok's proves a check (ciOKProvesNothing),
			// as GitHub's started_at does on the results route: the record's StartedAt, and where
			// a writer of an earlier release left none, the time of its last observation, its
			// completion where it completed, which is never before its start.
			run.startedAt = recordedStart(check.StartedAt, observed)
			// The newest run of ci-ok's from before the end decides where the record keeps one
			// beside its own run (cistore's Check.BeforeCIOKEnd), as it does on the results route
			// (ciRunReplaces).
			if before := check.BeforeCIOKEnd; before.CheckRunID > 0 && ciOKProvesNothing(run) {
				completed, _ := time.Parse(time.RFC3339, before.ObservedAt)
				run = &ciRun{id: int64(before.CheckRunID), name: p.name, status: ciRunCompleted, conclusion: before.Conclusion,
					htmlURL: before.URL, startedAt: recordedStart(before.StartedAt, completed), completedAt: completed}
			}
		}
		ci, result := ciAnswerOf(p.check, p.name, at, run, false, words)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			// A conclusion the event's cases do not list fails, as the results route reads it,
			// and the event, whose cases are a closed list, names it failure.
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}
	return answers, expiry, nil
}

// checkStatesTargetsAt derives each of head's checks that names a Bazel target (validCICheck
// takes it and it carries `ci_target`) from the reports CI stored at head's commit, read through
// q, as the results route does (targetCheckCI), and answers each by block id. It reads no CI
// record. A read that failed makes its check unread for read_failed, and the first such error is
// answered, so the settle tries again. Its detail is kept whole: the settler stores and publishes
// a read's state and case alone (stateAtSubject), so no reader sees the detail to need it cut.
func checkStatesTargetsAt(ctx context.Context, q cireports.Querier, head checkStateHead) (map[string]checkStateCI, error) {
	var answers map[string]checkStateCI
	var failed error
	at := head.newest()
	for _, check := range head.checks {
		label := docs.CheckAttributesOfBlock(check).CITarget
		if label == "" || !validCICheck(check, len(check.Results) > 0) {
			continue
		}
		if answers == nil {
			answers = map[string]checkStateCI{}
		}
		ci, result, err := targetCheckCI(ctx, q, check, at, lineWords{})
		if err != nil {
			if failed == nil {
				failed = err
			}
			detail := fmt.Sprintf("Dispatch could not read CI's reports of %s at %s: %v.", label, head.sha, err)
			ci, result = ciUnconcluded(check, label, &at, model.CIStateUnread, ciCaseReadFailed, detail, lineWords{}), nil
		}
		answers[check.BlockID] = checkStateCI{ci: ci, result: result}
	}
	return answers, failed
}

// newest is head as the reads of its CI name it: its repository and commit, with the lowest
// number of its pull requests.
func (head checkStateHead) newest() delivery.NewestHead {
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	for index, pr := range head.pullRequests {
		if index == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
	}
	return at
}

// ciCaseFailure is the case of a run that failed with a conclusion the event's cases do not list,
// one cicase.Ended does not take: GitHub's own failure.
const ciCaseFailure = string(cievidence.ConclusionFailure)

// ciReadSettles reports whether a settle whose read of CI answered err (checkStatesCIAt) settles
// the marks it read: where the read answered, and where a record overflowed, which no read mends
// (cistore.ErrRecordOverflowed). Any other failure is a read a later settle may mend, so the
// settle marks the issue again for a retry.
func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}

// recordedStart is a run's start as the CI record holds it: started, its StartedAt, where that
// reads, and else observed, the time the record observed the run, which is never before its start.
func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339, started); err == nil {
		return at
	}
	return observed
}
