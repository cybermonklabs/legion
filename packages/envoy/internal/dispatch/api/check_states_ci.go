package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// check_states_ci.go is the check states settler's one read of CI evidence (checkStatesCIAt): the
// listener's record of each head in its CI bucket, read through delivery.CIRecords, a
// cistore.Reader opened WithSettlerLookup, and never GitHub. It is the one file of the settler
// that names cistore's types, so the read can move to another copy of the record by a change of
// this file alone.

// checkStateHead is one subject the settler reads CI at: a commit (sha) of one repository (repo,
// `owner/name`), the checks to read there, each with the results recorded against it (validCICheck
// reads them), each pull request of that repository whose head the commit is or was
// (pullRequests), and the repository's CI checks map (ciMap), which names the App whose run proves
// each check and the account whose commit status may stand in for a run. The settler chooses the
// checks: a check whose `ci_repo` names another repository is no check of this subject's CI (R3).
type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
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

// checkStatesCIAt reads the CI of head's checks CI proves from the listener's record of head, and
// answers each one's read by block id, the bucket's expiry of the records it read (ciExpiry), and
// the read's error. A check CI proves is one validCICheck takes (it carries `ci_check`, keeps the
// rules of such a check and holds no recorded result); every other check is an ordinary one,
// whatever its `ci_check` says, and has no entry. Its run is the one of the name its `ci_check`
// names, trimmed (docs.CheckAttributesOfBlock), that the record counts (cistore.State.CIRun: a run
// of a suite whose workflow ran on an event GitHub does not count for the pull request is in no
// list of the record) and that the App head.ciMap names for that name made.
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
//   - Otherwise each check is read from its run as the results route reads one (ciAnswerOf): a
//     run that has not concluded is not_completed, success passes, neutral, skipped and cancelled
//     prove nothing, and every other conclusion fails, with GitHub's word as the case where the
//     event's cases list it, and failure where they do not. With no such run, the newest commit
//     status of the context decides where head.ciMap trusts its creator (ciStatusAnswer), unless
//     the name is one that carries a verdict (ciVerdictNames); with neither, the check is absent.
//     Where head.ciMap trusts a creator and the last read of the head's statuses did not take them
//     all (cistore.State.StatusesUnread), no kept status decides: the check is unread for
//     read_failed.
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
		if validCICheck(check, len(check.Results) > 0) {
			proved = append(proved, provedCheck{check: check, name: docs.CheckAttributesOfBlock(check).CICheck})
		}
	}
	if len(proved) == 0 {
		return nil, ciExpiry{}, nil
	}
	// The settler publishes no pull-request body line, so the `ci` lines are written with no
	// words kept (lineWords{} keeps no word that holds punctuation), and the database is not read
	// for them.
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	numbers := make([]string, 0, len(head.pullRequests))
	for index, pr := range head.pullRequests {
		if index == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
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
		app := strconv.FormatInt(head.ciMap.AppOf(p.name), 10)
		check, held := record.CIRun(p.name, app)
		if !held && !ciVerdictNames[p.name] {
			if record.StatusesUnread && head.ciMap.StatusCreator != nil {
				answers[p.check.BlockID] = checkStateCI{ci: ciUnconcluded(p.check, p.name, &at, model.CIStateUnread, ciCaseReadFailed,
					fmt.Sprintf("No CI run named %s counts at %s, the head of %s#%d, and the last read of its commit statuses there did not take them all, so no status the record kept proves anything.",
						p.name, at.HeadSHA, at.Repo, at.Number), words)}
				continue
			}
			if status, held := record.Statuses[contracts.CheckNameKey(p.name)]; held {
				answers[p.check.BlockID] = ciStatusAnswer(p.check, p.name, at, status, head.ciMap, words)
				continue
			}
		}
		var run *ciRun
		if held {
			run = &ciRun{id: int64(check.CheckRunID), name: p.name, status: check.Status, conclusion: check.Conclusion, htmlURL: check.URL}
			if run.status == ciRunCompleted {
				run.completedAt, _ = time.Parse(time.RFC3339, check.ObservedAt)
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

// ciVerdictNames are the check-run names that carry a verdict, which only their App's run of the
// name gives: a commit status of one of these names never stands in for it.
var ciVerdictNames = map[string]bool{"Legion verification": true, contracts.LegionVerdictCheck: true, "tester": true, "architect": true}

// ciStatusResultIDPrefix begins the id of a result a commit status derived, as ciResultIDPrefix
// begins a check run's. A status has no id of its own, so the rest of the id is the status's
// context, created_at, creator and creator_id, url-encoded: the pair of created_at and creator id
// names the status beside its context, though nothing makes that pair unique.
const ciStatusResultIDPrefix = "ci-status:"

// ciStatusAnswer reads a check CI proves from status, the newest commit status of the context
// its `ci_check` names at head, where no counted run of the name from its CI App stands there. The
// status counts only where its creator is the repository's CI status identity (m): a success
// passes, a failure or an error fails, and a pending status has not concluded. Any other status
// is no result, and no older status of the context is looked for.
func ciStatusAnswer(check displaymodel.CheckBlock, name string, head delivery.NewestHead, status cistore.Status, m cichecks.Map, words lineWords) checkStateCI {
	at := fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.Repo, head.Number)
	by := fmt.Sprintf("commit status %s created %s by %s (%d)", name, status.CreatedAt, status.CreatorLogin, status.CreatorID)
	switch {
	case m.StatusCreator == nil:
		return checkStateCI{ci: ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseAbsent,
			fmt.Sprintf("No CI run named %s counts at %s, and its repository names no CI status identity, so its %s proves nothing.", name, at, by), words)}
	case !m.TrustsStatusCreator(status.CreatorLogin, status.CreatorID):
		return checkStateCI{ci: ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseAbsent,
			fmt.Sprintf("No CI run named %s counts at %s, and its newest %s is not from the repository's CI status identity %s (%d), so it proves nothing.",
				name, at, by, m.StatusCreator.Login, m.StatusCreator.ID), words)}
	}
	var verdict, ciCase string
	switch status.State {
	case "success":
		verdict, ciCase = model.CIStatePass, string(cievidence.ConclusionSuccess)
	case "failure", "error":
		verdict, ciCase = model.CIStateFail, ciCaseFailure
	default:
		return checkStateCI{ci: ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("The newest %s is %s at %s, and has not concluded.", by, status.State, at), words)}
	}
	created, _ := time.Parse(time.RFC3339, status.CreatedAt)
	source := url.Values{"context": {name}, "created_at": {status.CreatedAt}, "creator": {status.CreatorLogin},
		"creator_id": {strconv.FormatInt(status.CreatorID, 10)}}
	observed := []string{"state: " + status.State, fmt.Sprintf("creator: %s (%d)", status.CreatorLogin, status.CreatorID), "created_at: " + status.CreatedAt}
	if status.URL != "" {
		observed = append(observed, status.URL)
	}
	result := displaymodel.CheckResult{
		ID:       ciStatusResultIDPrefix + source.Encode(),
		IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID,
		CheckVersion: check.Version, CheckSHA256: check.SHA256,
		Role: ciResultRole, Surface: check.Surface, Run: name, Observed: strings.Join(observed, "\n"),
		CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: verdict,
		Screenshots: []string{}, Actor: model.Actor{Kind: ciStatusActorKind, ID: status.CreatorLogin},
		CreatedAt: created,
	}
	ci := &model.CheckCI{
		Run: name, State: verdict, Case: ciCase,
		Detail: fmt.Sprintf("The newest %s is %s at %s, and no CI run named %s counts there.", by, status.State, at, name),
		Line:   fmt.Sprintf("- Check %s (%s): %s at %s, from the commit status the check names.", check.BlockID, check.When, verdict, head.HeadSHA),
		Commit: head.HeadSHA, Repo: head.Repo, Result: result.ID,
	}
	result.CommitRepo = &ci.Repo
	return checkStateCI{ci: ci, result: &result}
}

// ciStatusActorKind is the kind of actor a result a commit status derived names, whose id is the
// login of the account that posted the status.
const ciStatusActorKind = "github_account"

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
