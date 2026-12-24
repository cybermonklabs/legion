//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
	mapFailed    error
	keepExpired  bool
	merged       bool
	resultStore  *store.Pool
}

type checkStatePullRequest struct {
	number   int
	branch   string
	isFormer bool
	rowRepo  string
}

type checkStateCI struct {
	ci       *model.CheckCI
	result   *displaymodel.CheckResult
	fallback bool
}

func (h checkStateHead) usesBridge(check displaymodel.CheckBlock) bool {
	return validCICheck(check, hasOrdinaryResult(check.Results)) &&
		(isLegionSuiteJob(h.repo, docs.CheckAttributesOfBlock(check).CICheck) || hasCIAbsenceAt(&check, h.repo, h.sha))
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead) (map[string]checkStateCI, error) {
	type provedCheck struct {
		check displaymodel.CheckBlock
		name  string
	}
	var proved []provedCheck
	for _, check := range head.checks {
		if validCICheck(check, hasOrdinaryResult(check.Results)) {
			proved = append(proved, provedCheck{check: check, name: docs.CheckAttributesOfBlock(check).CICheck})
		}
	}
	if len(proved) == 0 {
		return nil, nil
	}
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	labels := make([]string, 0, len(head.pullRequests))
	named := make(map[int]bool, len(head.pullRequests))
	current := false
	for _, pr := range head.pullRequests {
		current = current || !pr.isFormer
		if named[pr.number] {
			continue
		}
		named[pr.number] = true
		if len(labels) == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
		labels = append(labels, "#"+strconv.Itoa(pr.number))
	}
	subject := head.repo
	if len(labels) > 0 {
		subject += " " + joinAnd(labels)
	}
	unread := func(detail string) map[string]checkStateCI {
		answers := make(map[string]checkStateCI, len(proved))
		for _, p := range proved {
			answers[p.check.BlockID] = bridgeUnread(p.check, p.name, at, detail, words)
		}
		return answers
	}
	if head.mapFailed != nil {
		return unread(fmt.Sprintf("Dispatch could not read the CI checks map of %s: %v.", head.repo, head.mapFailed)), head.mapFailed
	}
	recorded, err := evidence.Read(ctx, head.repo, head.sha)
	if err != nil {
		return unread(ciRecordUnreadDetail(subject, head.sha, err)), err
	}
	names := make([]string, 0, len(proved))
	for _, p := range proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	selected, byID := ciSelect(recorded, dispatch, head.ciMap, names, current, at)
	var verified, checkedAbsence bool
	answers := make(map[string]checkStateCI, len(proved))
	var bridgeErr error
	for _, p := range proved {
		selection := selected[p.name]
		hasFallback := hasCIAbsenceAt(&p.check, head.repo, head.sha)
		if hasFallback || isLegionSuiteJob(head.repo, p.name) {
			if !checkedAbsence {
				verified, checkedAbsence = eventAbsenceVerified(recorded), true
			}
			answer, err := eventBridgeCIAnswer(ctx, head.resultStore, verified, selection, byID, p.check, p.name, at, true, words)
			if err != nil {
				bridgeErr = errors.Join(bridgeErr, err)
				answer = bridgeUnread(p.check, p.name, at, "Dispatch could not preserve the named job's authority.", words)
			} else {
				answer = checkStatesBridgeAnswer(answer, hasFallback, p.check, p.name, at, words)
			}
			answers[p.check.BlockID] = answer
			continue
		}
		ci, result := ciAnswerOfSelection(p.check, p.name, at, selection, byID, words, ciCaseReadFailed)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}
	return answers, bridgeErr
}

func ciSelect(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*ciRun) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, head.Repo, ciHeadPlace(head)
	byID := make(map[int64]*ciRun, len(recorded.Runs))
	for _, run := range recorded.Runs {
		byID[run.ID] = ciRunOfRecord(run)
	}
	answers := cichecks.Select(input, names)
	for _, name := range writtenOnly {
		if answer, asked := answers[name]; asked && answer.Case == cichecks.CaseAbsent {
			answer.Detail += " " + ciDispatchWritesNoProof
			answers[name] = answer
		}
	}
	return answers, byID
}

const ciDispatchWritesNoProof = "Its only runs there are ones Dispatch writes itself, and a run Dispatch writes proves no check."

func ciRunOfRecord(run cievidence.CheckRun) *ciRun {
	return &ciRun{
		id: run.ID, name: run.Name, status: string(run.Status), conclusion: string(run.Conclusion),
		startedAt: run.StartedAt, completedAt: run.CompletedAt, htmlURL: run.URL, title: run.Output.Title, summary: run.Output.Summary,
		app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
}

func ciRecordUnreadDetail(subject, sha string, err error) string {
	return fmt.Sprintf("Dispatch could not read its CI record of %s at %s: %v.", subject, sha, err)
}

func legacyCheckStatesWithBridge(ctx context.Context, reader delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, map[int]legacyHeadExpiry, error) {
	if !slices.ContainsFunc(head.checks, head.usesBridge) {
		return legacyCheckStatesCI(ctx, reader, head)
	}
	if reader != nil {
		reader = &legacyCIHeadReads{reader: reader, reads: make(map[string]legacyCIHeadRead, len(head.pullRequests))}
	}
	answers, _, err := legacyCheckStatesCI(ctx, reader, head)
	if answers == nil {
		answers = make(map[string]checkStateCI)
	}
	bucket := readHeadCIRecords(ctx, reader, head)
	if bucket.err != nil && !errors.Is(bucket.err, cistore.ErrRecordOverflowed) && err == nil {
		err = bucket.err
	}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	for _, pr := range head.pullRequests {
		if at.Number == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
	}
	for _, check := range head.checks {
		if !head.usesBridge(check) {
			continue
		}
		name := docs.CheckAttributesOfBlock(check).CICheck
		answer, readErr := bridgeCIAnswer(ctx, head.resultStore, bucket, check, name, at, head.keepExpired, true, lineWords{})
		if readErr != nil {
			err = errors.Join(err, readErr)
		} else {
			answer = checkStatesBridgeAnswer(answer, hasCIAbsenceAt(&check, head.repo, head.sha), check, name, at, lineWords{})
		}
		answers[check.BlockID] = answer
	}
	return answers, bucket.expiry, err
}

func checkStatesBridgeAnswer(answer checkStateCI, hasFallback bool, check displaymodel.CheckBlock, name string, at delivery.NewestHead, words lineWords) checkStateCI {
	if answer.ci != nil {
		if answer.ci.State == model.CIStateFail && !cicase.Ended(answer.ci.Case) {
			answer.ci.Case = ciCaseFailure
		}
		return answer
	}
	if hasFallback {
		answer.fallback = true
	} else {
		answer.ci = ciUnconcluded(check, name, &at, model.CIStateNoResult, ciCaseAbsent, legionSuiteJobAbsentText, words)
	}
	return answer
}

type legacyCIHeadRead struct {
	state cistore.State
	held  bool
	err   error
}

type legacyCIHeadReads struct {
	reader delivery.CIRecords
	reads  map[string]legacyCIHeadRead
}

func (r *legacyCIHeadReads) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	read, found := r.reads[number]
	if !found {
		read.state, read.held, read.err = r.reader.Head(ctx, owner, repo, number, sha)
		r.reads[number] = read
	}
	return read.state, read.held, read.err
}

type headCIRecords struct {
	states   []cistore.State
	expiry   map[int]legacyHeadExpiry
	err      error
	retained *cistore.State
	problem  string
	settled  bool
	expired  bool
}

func readHeadCIRecords(ctx context.Context, records delivery.CIRecords, head checkStateHead) headCIRecords {
	owner, repo, err := refs.SplitGitHubRepo(head.repo)
	if err != nil {
		return headCIRecords{problem: err.Error(), err: err}
	}
	if records == nil {
		return headCIRecords{problem: "Dispatch runs with no CI bucket, so it holds no verified listener record"}
	}
	if len(head.pullRequests) == 0 {
		return headCIRecords{problem: "Dispatch knows no pull request at this head"}
	}
	bucket := headCIRecords{settled: true}
	seen := make(map[int]bool, len(head.pullRequests))
	numbers := make([]string, 0, len(head.pullRequests))
	var overflowed error
	noteExpiry := func(number int, earliest, latest time.Time, multiKey bool) {
		if !earliest.IsZero() || !latest.IsZero() {
			if bucket.expiry == nil {
				bucket.expiry = make(map[int]legacyHeadExpiry, len(head.pullRequests))
			}
			bucket.expiry[number] = legacyHeadExpiry{earliest: earliest, latest: latest, multiKey: multiKey}
		}
	}
	for _, pr := range head.pullRequests {
		if seen[pr.number] {
			continue
		}
		seen[pr.number] = true
		number := strconv.Itoa(pr.number)
		numbers = append(numbers, "#"+number)
		state, held, err := records.Head(ctx, owner, repo, number, head.sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			noteExpiry(pr.number, overflow.ExpiresAt, overflow.LastExpiresAt, overflow.MultiKey)
			if overflowed == nil {
				overflowed = err
			}
		case err != nil:
			if bucket.err == nil {
				bucket.err = err
			}
		case !held:
			bucket.settled = false
		default:
			noteExpiry(pr.number, state.ExpiresAt, state.LastExpiresAt, state.MultiKey)
			bucket.states = append(bucket.states, state)
			if len(state.HeadRecords) == 0 {
				bucket.settled = bucket.settled && verifiedCIRecord(&state)
			} else {
				for i := range state.HeadRecords {
					bucket.settled = bucket.settled && verifiedCIRecord(&state.HeadRecords[i])
				}
			}
		}
	}
	subject := head.repo + " " + joinAnd(numbers)
	switch {
	case bucket.err != nil:
		bucket.problem = fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, bucket.err)
	case overflowed != nil:
		bucket.err = overflowed
		bucket.problem = fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", subject, head.sha)
	case len(bucket.states) == 0:
		bucket.problem = fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.sha)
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

func (b headCIRecords) job(name string, ignoreRun bool) listenerCIJob {
	if b.problem != "" {
		return listenerCIJob{problem: b.problem}
	}
	var result listenerCIJob
	if !b.settled {
		result.problem = "not every pull request's listener record has a verified settlement for this commit"
	}
	if ignoreRun {
		return result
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
	if latest.Status != "" {
		result.run = ciRunFromRecord(name, latest)
	}
	return result
}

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
	observed, _ := time.Parse(time.RFC3339Nano, check.ObservedAt)
	if run.status == ciRunCompleted {
		run.completedAt = observed
	}
	run.startedAt = recordedStart(check.StartedAt, observed)
	if before := check.BeforeCIOKEnd; before.CheckRunID > 0 && ciOKProvesNothing(run) {
		completed, _ := time.Parse(time.RFC3339Nano, before.ObservedAt)
		return &ciRun{id: int64(before.CheckRunID), name: name, status: ciRunCompleted, conclusion: before.Conclusion,
			htmlURL: before.URL, startedAt: recordedStart(before.StartedAt, completed), completedAt: completed}
	}
	return run
}

func bridgeUnread(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words lineWords) checkStateCI {
	return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateUnread, ciCaseReadFailed,
		text.HeadRunes(detail, ciUnreadDetailRunes), words)}
}

func settledCIAnswer(check displaymodel.CheckBlock, name string, at delivery.NewestHead, run *ciRun, words lineWords) checkStateCI {
	if ciOKProvesNothing(run) {
		return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateNoResult, ciCaseAbsent,
			"This ci-ok run proves no check.", words)}
	}
	ci, result := ciAnswerOf(check, name, at, run, false, words)
	if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
		ci.Case = ciCaseFailure
	}
	return checkStateCI{ci: ci, result: result}
}

func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, started); err == nil {
		return at
	}
	return observed
}

const ciCaseFailure = string(cievidence.ConclusionFailure)
