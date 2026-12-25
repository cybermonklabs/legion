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
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	ci        *model.CheckCI
	result    *displaymodel.CheckResult
	fallback  bool
	failedJob *cichecks.Run
}

func (h checkStateHead) usesBridge(check displaymodel.CheckBlock) bool {
	return validCICheck(check, hasOrdinaryResult(check.Results)) &&
		(cichecks.IsWholeSuiteJob(docs.CheckAttributesOfBlock(check).CICheck) || hasCIAbsenceAt(&check, h.repo, h.sha))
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
			answers[p.check.BlockID] = checkStateCI{ci: ciUnconcluded(p.check, p.name, &at, model.CIStateUnread, ciCaseReadFailed,
				text.HeadRunes(detail, ciUnreadDetailRunes), words)}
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
	failures := selected
	if current && slices.ContainsFunc(recorded.Missing, incompleteCISuite) &&
		slices.ContainsFunc(recorded.Runs, func(run cievidence.CheckRun) bool {
			return string(run.Status) == ciRunCompleted && run.Conclusion.Class() == cievidence.ClassFail
		}) {
		observed := recorded
		observed.Missing = slices.DeleteFunc(slices.Clone(recorded.Missing), incompleteCISuite)
		input, _ := ciSelectionInput(observed, dispatch, head.ciMap, current, at)
		failures = cichecks.Select(input, names)
	}
	var verified, checkedAbsence bool
	answers := make(map[string]checkStateCI, len(proved))
	var bridgeErr error
	for _, p := range proved {
		selection := selected[p.name]
		hasFallback := hasCIAbsenceAt(&p.check, head.repo, head.sha)
		var answer checkStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			if !checkedAbsence {
				verified, checkedAbsence = eventAbsenceVerified(recorded), true
			}
			var err error
			answer, err = eventBridgeCIAnswer(ctx, head.resultStore, verified, selection, byID, p.check, p.name, at, true, words)
			if err != nil {
				bridgeErr = errors.Join(bridgeErr, err)
				answer = bridgeUnread(p.check, p.name, at, "Dispatch could not preserve the named job's authority.", words)
			} else {
				answer = checkStatesBridgeAnswer(answer, hasFallback, p.check, p.name, at, words)
			}
		} else {
			ci, result := ciAnswerOfSelection(p.check, p.name, at, selection, byID, words, ciCaseReadFailed)
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answer = checkStateCI{ci: ci, result: result}
		}
		if current && (answer.ci == nil || answer.ci.State != model.CIStateFail) {
			answer.failedJob = completedCIFailure(failures[p.name])
		}
		answers[p.check.BlockID] = answer
	}
	return answers, bridgeErr
}

func incompleteCISuite(gap cievents.Gap) bool {
	switch gap.Reason {
	case cievents.GapSuiteRunning, cievents.GapSuiteMissing, cievents.GapSuiteShort:
		return true
	default:
		return false
	}
}

func completedCIFailure(answer cichecks.Answer) *cichecks.Run {
	if answer.Case != "" || cievidence.Conclusion(answer.Conclusion).Class() != cievidence.ClassFail {
		return nil
	}
	for i := range answer.Runs {
		run := &answer.Runs[i]
		if run.Status == ciRunCompleted && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassFail {
			return run
		}
	}
	return nil
}

func ciSelectionInput(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, current bool, head delivery.NewestHead) (cichecks.Head, []string) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, head.Repo, ciHeadPlace(head)
	return input, writtenOnly
}

func ciSelect(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*ciRun) {
	input, writtenOnly := ciSelectionInput(recorded, dispatch, ciMap, current, head)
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
		answer.ci = ciUnconcluded(check, name, &at, model.CIStateNoResult, ciCaseAbsent, wholeCIJobAbsentText, words)
	}
	return answer
}

func bridgeUnread(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words lineWords) checkStateCI {
	return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateUnread, ciCaseReadFailed, detail, words)}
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
