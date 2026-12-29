package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
	resultStore  *store.Pool
}

type checkStatePullRequest struct {
	number   int
	branch   string
	isFormer bool
	rowRepo  string
}

type checkStateCI struct {
	ci         *model.CheckCI
	result     *displaymodel.CheckResult
	fallback   bool
	failedJobs cichecks.FailedRuns
}

type checkStatesRead struct {
	proved  []checkStatesProved
	at      delivery.NewestHead
	subject string
	current bool
	numbers []int
}

type checkStatesProved struct {
	check displaymodel.CheckBlock
	name  string
}

func checkStatesReadOf(head checkStateHead) checkStatesRead {
	var read checkStatesRead
	for _, check := range head.checks {
		if validCICheck(check, hasOrdinaryResult(check.Results)) {
			read.proved = append(read.proved, checkStatesProved{check: check, name: docs.CheckAttributesOfBlock(check).CICheck})
		}
	}
	if len(read.proved) == 0 {
		return read
	}
	read.at = delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	labels := make([]string, 0, len(head.pullRequests))
	read.numbers = make([]int, 0, len(head.pullRequests))
	for _, pr := range head.pullRequests {
		read.current = read.current || !pr.isFormer
		if slices.Contains(read.numbers, pr.number) {
			continue
		}
		if len(read.numbers) == 0 || pr.number < read.at.Number {
			read.at.Number = pr.number
		}
		labels = append(labels, "#"+strconv.Itoa(pr.number))
		read.numbers = append(read.numbers, pr.number)
	}
	read.subject = head.repo
	if len(labels) > 0 {
		read.subject += " " + joinAnd(labels)
	}
	return read
}

func (r checkStatesRead) names() []string {
	names := make([]string, 0, len(r.proved))
	for _, p := range r.proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (r checkStatesRead) answers(ctx context.Context, head checkStateHead, verified bool, selected map[string]cichecks.Answer, byID map[int64]*ciRun, failures map[string]cichecks.FailedRuns) (map[string]checkStateCI, error) {
	answers := make(map[string]checkStateCI, len(r.proved))
	var failed []error
	for _, p := range r.proved {
		selection := selected[p.name]
		hasFallback := hasCIAbsenceAt(&p.check, head.repo, head.sha)
		var answer checkStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			answer, err = eventBridgeCIAnswer(ctx, head.resultStore, verified, selection, byID, p.check, p.name, r.at, true, nil, lineWords{}, ciCaseReadFailed)
			if err != nil {
				failed = append(failed, fmt.Errorf("read the authority of job %s at %s %s: %w", p.name, r.subject, head.sha, err))
				continue
			}
			answer = checkStatesBridgeAnswer(answer, hasFallback, p.check, p.name, r.at, lineWords{})
		} else {
			ci, result := ciAnswerOfSelection(p.check, p.name, r.at, selection, byID, lineWords{}, ciCaseReadFailed)
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answer = checkStateCI{ci: ci, result: result}
		}
		answer.failedJobs = failures[p.name]
		answers[p.check.BlockID] = answer
	}
	if len(failed) > 0 {
		return nil, errors.Join(failed...)
	}
	return answers, nil
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead) (map[string]checkStateCI, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, nil
	}
	recorded, err := evidence.Read(ctx, head.repo, head.sha)
	if err != nil {
		return nil, fmt.Errorf("read the CI record of %s at %s: %w", read.subject, head.sha, err)
	}
	names := read.names()
	selected, byID := ciSelect(recorded, dispatch, head.ciMap, names, read.current, read.at)
	var failures map[string]cichecks.FailedRuns
	if read.current && slices.ContainsFunc(recorded.Runs, func(run cievidence.CheckRun) bool {
		return string(run.Status) == ciRunCompleted && run.Conclusion.Class() == cievidence.ClassFail
	}) {
		observed := recorded
		if slices.ContainsFunc(observed.Missing, incompleteCISuite) {
			observed.Missing = slices.DeleteFunc(slices.Clone(observed.Missing), incompleteCISuite)
		}
		input, _ := ciSelectionInput(observed, dispatch, head.ciMap, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	return read.answers(ctx, head, eventAbsenceVerified(recorded), selected, byID, failures)
}

func incompleteCISuite(gap cievents.Gap) bool {
	switch gap.Reason {
	case cievents.GapSuiteRunning, cievents.GapSuiteMissing, cievents.GapSuiteShort:
		return true
	default:
		return false
	}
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

func bridgeUnreadCase(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words lineWords, unreadCase string) checkStateCI {
	return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateUnread, unreadCase, detail, words)}
}

const ciCaseFailure = string(cievidence.ConclusionFailure)
