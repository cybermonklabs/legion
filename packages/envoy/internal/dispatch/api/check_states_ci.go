package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The same listener evidence controls a fallback at the write, the results read, the settler and
// the merge gate. None of those paths infer absence from a GitHub workflow declaration.

// checkStateHead is one subject the settler reads CI at: a commit (sha) of one repository (repo,
// `owner/name`), the checks to read there, each with the results recorded against it (validCICheck
// reads them), and each pull request of that repository whose head the commit is or was
// (pullRequests). The settler chooses the checks: a check whose `ci_repo` names another repository
// is no check of this subject's CI (R3).
type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	keepExpired  bool
	resultStore  *store.Pool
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

// checkStatesCIAt reads each pull request's listener record once. Ordinary CI checks use
// the folded run list as before. A stored fallback needs affirmative absence evidence,
// even if a folded name looks missing; only an expired former head can keep its stored proof.
// The result carries the bucket deadlines even on an overflow, so remaining records can
// still decide when their evidence changes.
func checkStatesCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, error) {
	var proved []int
	for i := range head.checks {
		if validCICheck(head.checks[i]) {
			proved = append(proved, i)
		}
	}
	if len(proved) == 0 {
		return nil, ciExpiry{}, nil
	}
	bucket := readHeadCIRecords(ctx, records, head)
	answers := make(map[string]checkStateCI, len(proved))
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	for _, pr := range head.pullRequests {
		if at.Number == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
	}
	var folded *cistore.State
	for _, i := range proved {
		check := &head.checks[i]
		name := docs.CheckAttributesOfBlock(*check).CICheck
		hasFallback := hasCIAbsenceAt(check, head.repo, head.sha)
		if hasFallback {
			ci, err := bridgeCIAnswer(ctx, head.resultStore, bucket, *check, name, at, head.keepExpired, lineWords{})
			if err != nil {
				bucket.err = errors.Join(bucket.err, err)
			}
			if ci.ci != nil {
				answers[check.BlockID] = ci
			}
			continue
		}
		if bucket.problem != "" {
			answers[check.BlockID] = bridgeUnread(*check, name, at, bucket.problem, lineWords{})
			continue
		}
		if folded == nil {
			record := cistore.MergeStates(bucket.states...)
			folded = &record
		}
		var run *ciRun
		if held, ok := folded.Checks[contracts.CheckNameKey(name)]; ok {
			run = ciRunFromRecord(name, held)
		}
		answers[check.BlockID] = settledCIAnswer(*check, name, at, run, lineWords{})
	}
	return answers, bucket.expiry, bucket.err
}

type headCIRecords struct {
	states  []cistore.State
	expiry  ciExpiry
	err     error
	problem string
	settled bool
	expired bool // every expected record was missing, without a read error
}

// readHeadCIRecords verifies each snapshot before any folding: a fold discards its settlement hash.
func readHeadCIRecords(ctx context.Context, records delivery.CIRecords, head checkStateHead) headCIRecords {
	owner, repo, named := strings.Cut(head.repo, "/")
	if !named {
		err := fmt.Errorf("the repository %q names no owner", head.repo)
		return headCIRecords{problem: err.Error(), err: err}
	}
	if records == nil {
		return headCIRecords{problem: "Dispatch runs with no CI bucket, so it holds no verified listener record"}
	}
	if len(head.pullRequests) == 0 {
		return headCIRecords{problem: "Dispatch knows no pull request at this head"}
	}
	var bucket headCIRecords
	bucket.settled = true
	for _, pr := range head.pullRequests {
		state, held, err := records.Head(ctx, owner, repo, strconv.Itoa(pr.number), head.sha)
		var overflow *cistore.OverflowError
		var expires prExpiry
		switch {
		case errors.As(err, &overflow):
			expires = prExpiry{earliest: overflow.ExpiresAt, latest: overflow.LastExpiresAt, multiKey: overflow.MultiKey, isFormer: pr.isFormer}
			if bucket.err == nil {
				bucket.err = err
			}
		case err != nil:
			bucket.err = err
			continue
		case !held:
			bucket.settled = false
			continue
		default:
			expires = prExpiry{earliest: state.ExpiresAt, latest: state.LastExpiresAt, multiKey: state.MultiKey, isFormer: pr.isFormer}
			bucket.states = append(bucket.states, state)
			if len(state.HeadRecords) == 0 {
				bucket.settled = bucket.settled && verifiedCIRecord(&state)
			} else {
				for i := range state.HeadRecords {
					bucket.settled = bucket.settled && verifiedCIRecord(&state.HeadRecords[i])
				}
			}
		}
		if bucket.expiry.byPR == nil {
			bucket.expiry.byPR = make(map[int]prExpiry)
		}
		bucket.expiry.byPR[pr.number] = expires
	}
	switch {
	case bucket.err != nil:
		bucket.problem = fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v", head.repo, head.sha, bucket.err)
	case len(bucket.states) == 0:
		bucket.problem = fmt.Sprintf("the listener's CI bucket holds no record of %s at %s", head.repo, head.sha)
		bucket.expired = true
	}
	return bucket
}

func verifiedCIRecord(state *cistore.State) bool {
	return !state.Overflowed && state.SettledHash != "" && state.SettledHash == state.Hash()
}

type listenerCIJob struct {
	run     *ciRun
	problem string
}

// job accepts absence only from verified records, and only with no named run or skipped runs
// alone. Main's bucket collapses Apps under one name, so a foreign or unknown App is unread:
// it could have replaced an Actions failure that this reader can no longer see.
func (b headCIRecords) job(name string) listenerCIJob {
	if b.problem != "" {
		return listenerCIJob{problem: b.problem}
	}
	var latest cistore.Check
	key := contracts.CheckNameKey(name)
	check := func(state *cistore.State) string {
		held, ok := state.Checks[key]
		if !ok {
			return ""
		}
		if held.AppID != contracts.GithubActionsAppID {
			return "the listener's record does not identify the named run as GitHub Actions; a same-named run may hide its result"
		}
		if held.Status == ciRunCompleted && held.Conclusion == "skipped" {
			if held.Concluded.CheckRunID > 0 {
				return "the listener records an earlier non-skipped run but does not identify its App"
			}
			return ""
		}
		if held.CheckRunID == latest.CheckRunID && latest.CheckRunID > 0 &&
			(held.Status != latest.Status || held.Conclusion != latest.Conclusion) {
			return "the listener's copies disagree on the named run's result"
		}
		if latest.Status == "" || held.CheckRunID > latest.CheckRunID {
			latest = held
		}
		return ""
	}
	for i := range b.states {
		state := &b.states[i]
		if len(state.HeadRecords) == 0 {
			if detail := check(state); detail != "" {
				return listenerCIJob{problem: detail}
			}
		} else {
			for j := range state.HeadRecords {
				if detail := check(&state.HeadRecords[j]); detail != "" {
					return listenerCIJob{problem: detail}
				}
			}
		}
	}
	var result listenerCIJob
	if latest.Status != "" {
		result.run = ciRunFromRecord(name, latest)
	}
	if !b.settled {
		result.problem = "not every pull request's listener record has a verified settlement for this commit"
	}
	return result
}

// The window may remember a later neutral run that does not appear in the bucket. Only
// a skipped observation of the same Actions run in the verified bucket explains its pass.
func (b headCIRecords) verifiesSkip(name string, id uint64) bool {
	if id == 0 || !b.settled || b.problem != "" {
		return false
	}
	key := contracts.CheckNameKey(name)
	matches := func(state *cistore.State) bool {
		run := state.Checks[key]
		return uint64(run.CheckRunID) == id && run.AppID == contracts.GithubActionsAppID &&
			run.Status == ciRunCompleted && run.Conclusion == "skipped" && run.Concluded.CheckRunID == 0
	}
	for i := range b.states {
		state := &b.states[i]
		if len(state.HeadRecords) == 0 {
			if matches(state) {
				return true
			}
			continue
		}
		for j := range state.HeadRecords {
			if matches(&state.HeadRecords[j]) {
				return true
			}
		}
	}
	return false
}

func ciRunFromRecord(name string, check cistore.Check) *ciRun {
	run := &ciRun{id: int64(check.CheckRunID), name: name, status: check.Status, conclusion: check.Conclusion, htmlURL: check.URL}
	observed, _ := time.Parse(time.RFC3339, check.ObservedAt)
	if run.status == ciRunCompleted {
		run.completedAt = observed
	}
	run.startedAt = recordedStart(check.StartedAt, observed)
	if before := check.BeforeCIOKEnd; before.CheckRunID > 0 && ciOKProvesNothing("", run) {
		completed, _ := time.Parse(time.RFC3339, before.ObservedAt)
		return &ciRun{id: int64(before.CheckRunID), name: name, status: ciRunCompleted, conclusion: before.Conclusion,
			htmlURL: before.URL, startedAt: recordedStart(before.StartedAt, completed), completedAt: completed}
	}
	return run
}

func keptMergedCIStates(ctx context.Context, q queryer, head delivery.NewestHead, checks []displaymodel.CheckBlock) (headStates, error) {
	var states headStates
	if !slices.ContainsFunc(checks, validCICheck) {
		return states, nil
	}
	runs, held, err := delivery.MergedHeadCI(ctx, q, head.Repo, head.HeadSHA)
	if err != nil || !held {
		return states, err
	}
	states.repo, states.head = head.Repo, head.HeadSHA
	states.pullRequests = []int{head.Number}
	subject := checkStateSubject{repo: head.Repo, head: head.HeadSHA, pullRequests: []checkStatePullRequest{{number: head.Number}}}
	for _, check := range checks {
		if !validCICheck(check) {
			continue
		}
		name := docs.CheckAttributesOfBlock(check).CICheck
		run, ok := runs.Checks[contracts.CheckNameKey(name)]
		if !ok {
			continue
		}
		answer := settledCIAnswer(check, name, head, ciRunFromRecord(name, run), lineWords{})
		var derived []displaymodel.CheckResult
		if answer.result != nil {
			derived = []displaymodel.CheckResult{placedDerived(*answer.result)}
		}
		states.checks = append(states.checks, check.BlockID)
		states.states = append(states.states, stateAtSubject(check, subject, answer, true, derived))
	}
	return states, nil
}

func bridgeUnread(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words lineWords) checkStateCI {
	return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateUnread, ciCaseReadFailed,
		text.HeadRunes(detail, ciUnreadDetailRunes), words)}
}

func settledCIAnswer(check displaymodel.CheckBlock, name string, at delivery.NewestHead, run *ciRun, words lineWords) checkStateCI {
	ci, result := ciAnswerOf(check, name, at, run, false, words)
	if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
		// The event has a closed set of cases. Every unlisted failure still fails.
		ci.Case = ciCaseFailure
	}
	return checkStateCI{ci: ci, result: result}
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
