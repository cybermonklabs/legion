//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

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

func checkStatesReadOf(head core.CheckStateHead) checkStatesRead {
	var read checkStatesRead
	for _, check := range head.Checks {
		if core.ValidCICheck(check, core.HasOrdinaryResult(check.Results)) {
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
		read.subject += " " + core.JoinAnd(labels)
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

func (r checkStatesRead) answers(ctx context.Context, head core.CheckStateHead, verified bool, selected map[string]cichecks.Answer, byID map[int64]*core.CiRun, failures map[string]cichecks.FailedRuns) (map[string]core.CheckStateCI, error) {
	answers := make(map[string]core.CheckStateCI, len(r.proved))
	var failed []error
	for _, p := range r.proved {
		selection := selected[p.name]
		hasFallback := core.HasCIAbsenceAt(&p.check, head.Repo, head.Sha)
		var answer core.CheckStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			answer, err = core.EventBridgeCIAnswer(ctx, head.ResultStore, verified, selection, byID, p.check, p.name, r.at, true, nil, core.LineWords{}, core.CiCaseReadFailed)
			if err != nil {
				failed = append(failed, fmt.Errorf("read the authority of job %s at %s %s: %w", p.name, r.subject, head.Sha, err))
				continue
			}
			answer = checkStatesBridgeAnswer(answer, hasFallback, p.check, p.name, r.at, core.LineWords{})
		} else {
			ci, result := core.CiAnswerOfSelection(p.check, p.name, r.at, selection, byID, core.LineWords{}, core.CiCaseReadFailed)
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answer = core.CheckStateCI{Ci: ci, Result: result}
		}
		answer.FailedJobs = failures[p.name]
		answers[p.check.BlockID] = answer
	}
	if len(failed) > 0 {
		return nil, errors.Join(failed...)
	}
	return answers, nil
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head core.CheckStateHead) (map[string]core.CheckStateCI, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, nil
	}
	recorded, err := evidence.Read(ctx, head.Repo, head.Sha)
	if err != nil {
		return nil, fmt.Errorf("read the CI record of %s at %s: %w", read.subject, head.Sha, err)
	}
	names := read.names()
	selected, byID := core.CiSelect(recorded, dispatch, head.CiMap, names, read.current, read.at)
	var failures map[string]cichecks.FailedRuns
	if read.current && slices.ContainsFunc(recorded.Runs, func(run cievidence.CheckRun) bool {
		return string(run.Status) == core.CiRunCompleted && run.Conclusion.Class() == cievidence.ClassFail
	}) {
		observed := recorded
		if slices.ContainsFunc(observed.Missing, incompleteCISuite) {
			observed.Missing = slices.DeleteFunc(slices.Clone(observed.Missing), incompleteCISuite)
		}
		input, _ := core.CiSelectionInput(observed, dispatch, head.CiMap, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	return read.answers(ctx, head, core.EventAbsenceVerified(recorded), selected, byID, failures)
}

func incompleteCISuite(gap cievents.Gap) bool {
	switch gap.Reason {
	case cievents.GapSuiteRunning, cievents.GapSuiteMissing, cievents.GapSuiteShort:
		return true
	default:
		return false
	}
}

func checkStatesBridgeAnswer(answer core.CheckStateCI, hasFallback bool, check displaymodel.CheckBlock, name string, at delivery.NewestHead, words core.LineWords) core.CheckStateCI {
	if answer.Ci != nil {
		if answer.Ci.State == model.CIStateFail && !cicase.Ended(answer.Ci.Case) {
			answer.Ci.Case = ciCaseFailure
		}
		return answer
	}
	if hasFallback {
		answer.Fallback = true
	} else {
		answer.Ci = core.CiUnconcluded(check, name, &at, model.CIStateNoResult, core.CiCaseAbsent, core.WholeCIJobAbsentText, words)
	}
	return answer
}

const ciCaseFailure = string(cievidence.ConclusionFailure)
