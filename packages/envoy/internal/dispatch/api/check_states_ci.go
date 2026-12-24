//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
	mapFailed    error
}

type checkStatePullRequest struct {
	number    int
	branch    string
	isFormer  bool
	rowRepo   string
	wholeRead string
}

type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
}

type ciExpiry struct {
	byPR map[checkStatePRRow]prExpiry
}

type checkStatePRRow struct {
	repo   string
	number int
}

type prExpiry struct {
	earliest, latest   time.Time
	multiKey, isFormer bool
}

type ciWholeReads struct {
	ask, clear []checkStatePRRow
}

func checkStatesListenerCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, ciWholeReads, error) {
	type provedCheck struct {
		check displaymodel.CheckBlock
		name  string
	}
	var proved []provedCheck
	for _, check := range head.checks {
		if validCICheck(check, len(check.Results) > 0) {
			name := docs.CheckAttributesOfBlock(check).CICheck
			proved = append(proved, provedCheck{check: check, name: name})
		}
	}
	if len(proved) == 0 {
		return nil, ciExpiry{}, ciWholeReads{}, nil
	}
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	labels := make([]string, 0, len(head.pullRequests))
	numbers := make([]int, 0, len(head.pullRequests))
	current := false
	for _, pr := range head.pullRequests {
		current = current || !pr.isFormer
		if slices.Contains(numbers, pr.number) {
			continue
		}
		if len(numbers) == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
		labels = append(labels, "#"+strconv.Itoa(pr.number))
		numbers = append(numbers, pr.number)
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
	var expiry ciExpiry
	if head.mapFailed != nil {
		return unread(fmt.Sprintf("Dispatch could not read the CI checks map of %s: %v.", head.repo, head.mapFailed)), expiry, ciWholeReads{}, head.mapFailed
	}
	owner, name, named := strings.Cut(head.repo, "/")
	if !named {
		err := fmt.Errorf("the repository %q names no owner", head.repo)
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, err)), expiry, ciWholeReads{}, err
	}
	if records == nil {
		return unread(fmt.Sprintf("Dispatch runs with no CI bucket, so it holds no record of %s at %s.", subject, head.sha)), expiry, ciWholeReads{}, nil
	}
	reads, failed := readCIRecords(ctx, records, owner, name, numbers, head.sha)
	var overflowed error
	held := make(map[int]cistore.State, len(reads))
	deadlines := make(map[int]prExpiry, len(reads))
	for _, read := range reads {
		switch {
		case read.overflow != nil:
			deadlines[read.number] = prExpiry{earliest: read.overflow.ExpiresAt, latest: read.overflow.LastExpiresAt, multiKey: read.overflow.MultiKey}
			if overflowed == nil {
				overflowed = read.overflow
			}
		case read.held:
			deadlines[read.number] = prExpiry{earliest: read.state.ExpiresAt, latest: read.state.LastExpiresAt, multiKey: read.state.MultiKey}
			held[read.number] = read.state
		}
	}
	for _, pr := range head.pullRequests {
		deadline, read := deadlines[pr.number]
		if !read {
			continue
		}
		if expiry.byPR == nil {
			expiry.byPR = make(map[checkStatePRRow]prExpiry, len(head.pullRequests))
		}
		deadline.isFormer = pr.isFormer
		expiry.byPR[checkStatePRRow{repo: pr.rowRepo, number: pr.number}] = deadline
	}
	switch {
	case failed != nil:
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, failed)), expiry, ciWholeReads{}, failed
	case overflowed != nil:
		return unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", subject, head.sha)), expiry, ciWholeReads{}, overflowed
	case len(held) == 0:
		return unread(fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.sha)), expiry, ciWholeReads{}, nil
	}
	recorded := ciRecordedHeadOf(reads)

	names := make([]string, 0, len(proved))
	for _, p := range proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	selected, byID := ciSelectRecorded(recorded, head.ciMap, names, current, at)
	answers := make(map[string]checkStateCI, len(proved))
	needsRead := !recorded.RunsWhole
	for _, p := range proved {
		answer := selected[p.name]
		needsRead = needsRead || len(answer.Missing) > 0
		ci, result := ciAnswerOfSelection(p.check, p.name, at, answer, byID, words, ciCaseReadFailed)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}

	var whole ciWholeReads
	for _, pr := range head.pullRequests {
		if pr.isFormer {
			continue
		}
		state, found := held[pr.number]
		settled := found && state.RunsWhole && state.HoldsEverySuite()
		row := checkStatePRRow{repo: pr.rowRepo, number: pr.number}
		switch {
		case settled && pr.wholeRead == head.sha:
			whole.clear = append(whole.clear, row)
		case !settled && needsRead && pr.wholeRead != head.sha:
			whole.ask = append(whole.ask, row)
		}
	}
	return answers, expiry, whole, nil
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

type ciRecordedHead struct {
	Found      bool
	Overflowed bool
	RunsWhole  bool
	Runs       []cichecks.Run
	Suites     map[int64]cichecks.Suite
	HeldSuites map[int64]bool
}

func readCIRecordedHead(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) (ciRecordedHead, error) {
	reads, err := readCIRecords(ctx, records, owner, repo, numbers, sha)
	if err != nil {
		return ciRecordedHead{}, err
	}
	return ciRecordedHeadOf(reads), nil
}

func (g *ciGate) noteRecords(owner, repo string, numbers []int, sha string) {
	for _, number := range numbers {
		if key := cistore.RevisionKey(owner, repo, strconv.Itoa(number), sha); !slices.Contains(g.records, key) {
			g.records = append(g.records, key)
		}
	}
}

func ciRecordReadsCounted(ctx context.Context) (context.Context, func() (watches, gets int64)) {
	counted, count := cistore.WithReadCount(ctx)
	return counted, func() (int64, int64) { return count.Watches(), count.Gets() }
}

type ciRecordRead struct {
	number   int
	state    cistore.State
	held     bool
	overflow *cistore.OverflowError
}

func readCIRecords(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) ([]ciRecordRead, error) {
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
			reads = append(reads, ciRecordRead{number: number, overflow: overflow})
		case err != nil:
			if failed == nil {
				failed = err
			}
		default:
			reads = append(reads, ciRecordRead{number: number, state: state, held: held})
		}
	}
	return reads, failed
}

func ciRecordedHeadOf(reads []ciRecordRead) ciRecordedHead {
	var states []cistore.State
	for _, read := range reads {
		switch {
		case read.overflow != nil:
			return ciRecordedHead{Overflowed: true}
		case read.held:
			states = append(states, read.state)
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

const ciCaseFailure = string(cievidence.ConclusionFailure)

func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}

func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339, started); err == nil {
		return at
	}
	return observed
}
