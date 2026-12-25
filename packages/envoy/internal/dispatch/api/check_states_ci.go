package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
}

type checkStatePullRequest struct {
	number   int
	branch   string
	isFormer bool
	rowRepo  string
}

type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead) (map[string]checkStateCI, error) {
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
		return nil, nil
	}
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	current := false
	for _, pr := range head.pullRequests {
		current = current || !pr.isFormer
		if at.Number == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
	}
	recorded, err := evidence.Read(ctx, head.repo, head.sha)
	if err != nil {
		return nil, fmt.Errorf("read the CI record of %s #%d at %s: %w", head.repo, at.Number, head.sha, err)
	}
	names := make([]string, 0, len(proved))
	for _, p := range proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	selected, byID := ciSelect(recorded, dispatch, head.ciMap, names, current, at)
	answers := make(map[string]checkStateCI, len(proved))
	for _, p := range proved {
		ci, result := ciAnswerOfSelection(p.check, p.name, at, selected[p.name], byID, words, ciCaseReadFailed)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}
	return answers, nil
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
		completedAt: run.CompletedAt, htmlURL: run.URL, title: run.Output.Title, summary: run.Output.Summary,
		app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
}

func ciRecordUnreadDetail(subject, sha string, err error) string {
	return fmt.Sprintf("Dispatch could not read its CI record of %s at %s: %v.", subject, sha, err)
}

const ciCaseFailure = string(cievidence.ConclusionFailure)
