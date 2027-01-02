package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func checkStatesReadOf(head checkkit.CheckStateHead) checkStatesRead {
	var read checkStatesRead
	for _, check := range head.Checks {
		if checkkit.ValidCICheck(check, checkkit.HasOrdinaryResult(check.Results)) {
			read.proved = append(read.proved, checkStatesProved{check: check, name: docs.CheckAttributesOfBlock(check).CICheck})
		}
	}
	if len(read.proved) == 0 {
		return read
	}
	read.at = delivery.NewestHead{Repo: head.Repo, HeadSHA: head.Sha}
	labels := make([]string, 0, len(head.PullRequests))
	read.numbers = make([]int, 0, len(head.PullRequests))
	for _, pr := range head.PullRequests {
		read.current = read.current || !pr.IsFormer
		if slices.Contains(read.numbers, pr.Number) {
			continue
		}
		if len(read.numbers) == 0 || pr.Number < read.at.Number {
			read.at.Number = pr.Number
		}
		labels = append(labels, "#"+strconv.Itoa(pr.Number))
		read.numbers = append(read.numbers, pr.Number)
	}
	read.subject = head.Repo
	if len(labels) > 0 {
		read.subject += " " + checkkit.JoinAnd(labels)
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

func (r checkStatesRead) answers(ctx context.Context, head checkkit.CheckStateHead, verified bool, selected map[string]cichecks.Answer, byID map[int64]*core.CiRun, failures map[string]cichecks.FailedRuns) (map[string]checkkit.CheckStateCI, error) {
	answers := make(map[string]checkkit.CheckStateCI, len(r.proved))
	var failed []error
	for _, p := range r.proved {
		selection := selected[p.name]
		hasFallback := checkkit.HasCIAbsenceAt(&p.check, head.Repo, head.Sha)
		var answer checkkit.CheckStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			answer, err = checkkit.EventBridgeCIAnswer(ctx, head.ResultStore, verified, selection, byID, p.check, p.name, r.at, true, nil, checkkit.CiCaseReadFailed)
			if err != nil {
				failed = append(failed, fmt.Errorf("read the authority of job %s at %s %s: %w", p.name, r.subject, head.Sha, err))
				continue
			}
			answer = checkStatesBridgeAnswer(answer, hasFallback, p.check, p.name, r.at)
		} else {
			ci, result := checkkit.CiAnswerOfSelection(p.check, p.name, r.at, selection, byID, checkkit.CiCaseReadFailed)
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answer = checkkit.CheckStateCI{Ci: ci, Result: result}
		}
		answer.FailedJobs = failures[p.name]
		answers[p.check.BlockID] = answer
	}
	if len(failed) > 0 {
		return nil, errors.Join(failed...)
	}
	return answers, nil
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkkit.CheckStateHead) (map[string]checkkit.CheckStateCI, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, nil
	}
	recorded, err := evidence.Read(ctx, head.Repo, head.Sha)
	if err != nil {
		return nil, fmt.Errorf("read the CI record of %s at %s: %w", read.subject, head.Sha, err)
	}
	names := read.names()
	selected, byID := checkkit.CiSelect(recorded, dispatch, head.CiMap, names, read.current, read.at)
	var failures map[string]cichecks.FailedRuns
	if read.current && slices.ContainsFunc(recorded.Runs, func(run cievidence.CheckRun) bool {
		return string(run.Status) == checkkit.CiRunCompleted && run.Conclusion.Class() == cievidence.ClassFail
	}) {
		observed := recorded
		if slices.ContainsFunc(observed.Missing, incompleteCISuite) {
			observed.Missing = slices.DeleteFunc(slices.Clone(observed.Missing), incompleteCISuite)
		}
		input, _ := checkkit.CiSelectionInput(observed, dispatch, head.CiMap, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	return read.answers(ctx, head, checkkit.EventAbsenceVerified(recorded), selected, byID, failures)
}

func incompleteCISuite(gap cievents.Gap) bool {
	switch gap.Reason {
	case cievents.GapSuiteRunning, cievents.GapSuiteMissing, cievents.GapSuiteShort:
		return true
	default:
		return false
	}
}

func checkStatesBridgeAnswer(answer checkkit.CheckStateCI, hasFallback bool, check displaymodel.CheckBlock, name string, at delivery.NewestHead) checkkit.CheckStateCI {
	if answer.Ci != nil {
		if answer.Ci.State == model.CIStateFail && !cicase.Ended(answer.Ci.Case) {
			answer.Ci.Case = ciCaseFailure
		}
		return answer
	}
	if hasFallback {
		answer.Fallback = true
	} else {
		answer.Ci = checkkit.CiUnconcluded(check, name, &at, model.CIStateNoResult, checkkit.CiCaseAbsent, checkkit.WholeCIJobAbsentText)
	}
	return answer
}

const ciCaseFailure = string(cievidence.ConclusionFailure)
