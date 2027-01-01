package checkkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type CheckStateHead struct {
	Repo, Sha    string                    `json:"-" dispatch:"private"`
	Checks       []displaymodel.CheckBlock `json:"-" dispatch:"private"`
	PullRequests []checkStatePullRequest   `json:"-" dispatch:"private"`
	CiMap        cichecks.Map              `json:"-" dispatch:"private"`
	KeepExpired  bool                      `json:"-" dispatch:"private"`
	ResultStore  *store.Pool               `json:"-" dispatch:"private"`
}

type checkStatePullRequest struct {
	Number    int    `json:"-" dispatch:"private"`
	Branch    string `json:"-" dispatch:"private"`
	IsFormer  bool   `json:"-" dispatch:"private"`
	RowRepo   string `json:"-" dispatch:"private"`
	WholeRead string `json:"-" dispatch:"private"`
	WholeAsks int64  `json:"-" dispatch:"private"`
}

type CheckStateCI struct {
	Ci           *model.CheckCI            `json:"-" dispatch:"private"`
	Result       *displaymodel.CheckResult `json:"-" dispatch:"private"`
	Fallback     bool                      `json:"-" dispatch:"private"`
	FailedJobs   cichecks.FailedRuns       `json:"-" dispatch:"private"`
	cannotDecide cichecks.Answer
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

type ciRecordedHead struct {
	Found      bool
	Overflowed bool
	RunsWhole  bool
	Runs       []cichecks.Run
	Suites     map[int64]cichecks.Suite
	HeldSuites map[int64]bool
}

func (g *CiGate) noteRecords(owner, repo string, numbers []int, sha string) {
	for _, number := range numbers {
		if key := cistore.RevisionKey(owner, repo, strconv.Itoa(number), sha); !slices.Contains(g.Records, key) {
			g.Records = append(g.Records, key)
		}
	}
}

type ciRecordRead struct {
	Number   int                    `json:"-" dispatch:"private"`
	State    cistore.State          `json:"-" dispatch:"private"`
	Held     bool                   `json:"-" dispatch:"private"`
	Overflow *cistore.OverflowError `json:"-" dispatch:"private"`
}

func ReadCIRecords(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) ([]ciRecordRead, error) {
	if records == nil {
		return nil, nil
	}
	reads := make([]ciRecordRead, 0, len(numbers))
	var failed error
	for _, number := range numbers {
		state, held, err := records.Head(ctx, owner, repo, strconv.Itoa(number), sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			reads = append(reads, ciRecordRead{Number: number, Overflow: overflow})
		case err != nil:
			if failed == nil {
				failed = err
			}
		default:
			reads = append(reads, ciRecordRead{Number: number, State: state, Held: held})
		}
	}
	return reads, failed
}

func CiRecordedHeadOf(reads []ciRecordRead) ciRecordedHead {
	var states []cistore.State
	for _, read := range reads {
		switch {
		case read.Overflow != nil:
			return ciRecordedHead{Overflowed: true}
		case read.Held:
			states = append(states, read.State)
		}
	}
	if len(states) == 0 {
		return ciRecordedHead{}
	}
	record := cistore.MergeStates(states...)
	head := ciRecordedHead{Found: true, RunsWhole: record.RunsWhole, Suites: map[int64]cichecks.Suite{}, HeldSuites: map[int64]bool{}}
	add := func(key string, check cistore.Check) {
		run := ciRecordedRun(key, check)
		head.Runs = append(head.Runs, run)
		if run.SuiteID != 0 {
			head.HeldSuites[run.SuiteID] = true
		}
	}
	for key, check := range record.Checks {
		add(key, check)
	}
	for key, runs := range record.Runs {
		for _, check := range runs {
			add(key, check)
		}
	}
	slices.SortFunc(head.Runs, func(a, b cichecks.Run) int { return cmp.Compare(a.ID, b.ID) })
	for key := range record.TrimmedSuites() {
		if id, err := strconv.ParseInt(key, 10, 64); err == nil {
			head.HeldSuites[id] = true
		}
	}
	for key, facts := range record.SuiteFacts {
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil {
			continue
		}
		switch {
		case facts.Known():
			suite := cichecks.Suite{State: cichecks.SuiteKnown, Path: facts.Path, Event: facts.Event}
			suite.WorkflowRunID, _ = strconv.ParseInt(facts.RunID, 10, 64)
			for _, attempt := range facts.Attempts {
				started, _ := time.Parse(time.RFC3339, attempt.StartedAt)
				suite.Attempts = append(suite.Attempts, cichecks.Attempt{Number: attempt.Number, StartedAt: started})
			}
			head.Suites[id] = suite
		case facts.Listed:
			head.Suites[id] = cichecks.Suite{State: cichecks.SuiteListed}
		}
	}
	return head
}
func verifiedCIRecord(state *cistore.State) bool {
	return !state.Overflowed && state.RunsWhole && state.SettledHash != "" && state.SettledHash == state.Hash()
}
func listenerAbsenceVerified(reads []ciRecordRead) bool {
	if len(reads) == 0 {
		return false
	}
	for _, read := range reads {
		if !read.Held || read.Overflow != nil {
			return false
		}
		if len(read.State.HeadRecords) == 0 {
			if !verifiedCIRecord(&read.State) {
				return false
			}
		} else {
			for i := range read.State.HeadRecords {
				if !verifiedCIRecord(&read.State.HeadRecords[i]) {
					return false
				}
			}
		}
	}
	return true
}

func ciRecordedRun(key string, check cistore.Check) cichecks.Run {
	run := cichecks.Run{ID: int64(check.CheckRunID), Name: cmp.Or(check.Name, key), Status: check.Status,
		Conclusion: check.Conclusion, URL: check.URL}
	run.AppID, _ = strconv.ParseInt(check.AppID, 10, 64)
	run.SuiteID, _ = strconv.ParseInt(check.SuiteID, 10, 64)
	if contracts.NamesCIOK(run.Name) {
		observed, _ := time.Parse(time.RFC3339, check.ObservedAt)
		run.StartedAt = recordedStart(check.StartedAt, observed)
	} else {
		run.StartedAt, _ = time.Parse(time.RFC3339, check.StartedAt)
	}
	run.CompletedAt, _ = time.Parse(time.RFC3339, check.CompletedAt)
	return run
}

func bridgeUnreadCase(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words LineWords, unreadCase string) CheckStateCI {
	return CheckStateCI{Ci: CiUnconcluded(check, name, &at, model.CIStateUnread, unreadCase, detail, words)}
}

func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, started); err == nil {
		return at
	}
	return observed
}
