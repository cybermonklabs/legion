package checkkit

import (
	"fmt"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type CheckStateHead struct {
	Repo, Sha    string                    `json:"-" dispatch:"private"`
	Checks       []displaymodel.CheckBlock `json:"-" dispatch:"private"`
	PullRequests []checkStatePullRequest   `json:"-" dispatch:"private"`
	CiMap        cichecks.Map              `json:"-" dispatch:"private"`
	ResultStore  *store.Pool               `json:"-" dispatch:"private"`
}

type checkStatePullRequest struct {
	Number   int    `json:"-" dispatch:"private"`
	Branch   string `json:"-" dispatch:"private"`
	IsFormer bool   `json:"-" dispatch:"private"`
	RowRepo  string `json:"-" dispatch:"private"`
}

type CheckStateCI struct {
	Ci         *model.CheckCI            `json:"-" dispatch:"private"`
	Result     *displaymodel.CheckResult `json:"-" dispatch:"private"`
	Fallback   bool                      `json:"-" dispatch:"private"`
	FailedJobs cichecks.FailedRuns       `json:"-" dispatch:"private"`
}

func CiSelectionInput(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, current bool, head delivery.NewestHead) (cichecks.Head, []string) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, head.Repo, ciHeadPlace(head)
	return input, writtenOnly
}

func CiSelect(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*core.CiRun) {
	input, writtenOnly := CiSelectionInput(recorded, dispatch, ciMap, current, head)
	byID := make(map[int64]*core.CiRun, len(recorded.Runs))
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

func ciRunOfRecord(run cievidence.CheckRun) *core.CiRun {
	return &core.CiRun{
		Id: run.ID, Name: run.Name, Status: string(run.Status), Conclusion: string(run.Conclusion),
		StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, HtmlURL: run.URL, Title: run.Output.Title, Summary: run.Output.Summary,
		App: core.CiApp{Id: run.AppID, Slug: run.AppSlug},
	}
}

func ciRecordUnreadDetail(subject, sha string, err error) string {
	return fmt.Sprintf("Dispatch could not read its CI record of %s at %s: %v.", subject, sha, err)
}

func bridgeUnreadCase(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, unreadCase string) CheckStateCI {
	return CheckStateCI{Ci: CiUnconcluded(check, name, &at, model.CIStateUnread, unreadCase, detail)}
}
