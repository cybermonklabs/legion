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
	resultStore  *store.Pool
}

type checkStatePullRequest struct {
	number    int
	branch    string
	isFormer  bool
	rowRepo   string
	wholeRead string
}

type checkStateCI struct {
	ci           *model.CheckCI
	result       *displaymodel.CheckResult
	fallback     bool
	failedJobs   cichecks.FailedRuns
	cannotDecide cichecks.Answer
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

func checkStatesReadOf(head checkStateHead) (checkStatesRead, map[string]checkStateCI, error) {
	var read checkStatesRead
	for _, check := range head.checks {
		if validCICheck(check, hasOrdinaryResult(check.Results)) {
			read.proved = append(read.proved, checkStatesProved{check: check, name: docs.CheckAttributesOfBlock(check).CICheck})
		}
	}
	if len(read.proved) == 0 {
		return read, nil, nil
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
	if head.mapFailed != nil {
		return read, read.unread(fmt.Sprintf("Dispatch could not read the CI checks map of %s: %v.", head.repo, head.mapFailed)), head.mapFailed
	}
	return read, nil, nil
}

func (r checkStatesRead) unread(detail string) map[string]checkStateCI {
	answers := make(map[string]checkStateCI, len(r.proved))
	for _, p := range r.proved {
		ci, _ := ciAnswerOfSelection(p.check, p.name, r.at, cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}, nil, lineWords{}, ciCaseReadFailed)
		answers[p.check.BlockID] = checkStateCI{ci: ci}
	}
	return answers
}

func (r checkStatesRead) names() []string {
	names := make([]string, 0, len(r.proved))
	for _, p := range r.proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (r checkStatesRead) answers(ctx context.Context, head checkStateHead, verified bool, bucket *headCIRecords, selected map[string]cichecks.Answer, byID map[int64]*ciRun, failures map[string]cichecks.FailedRuns) (map[string]checkStateCI, error) {
	answers := make(map[string]checkStateCI, len(r.proved))
	var bridgeErr error
	for _, p := range r.proved {
		selection := selected[p.name]
		hasFallback := hasCIAbsenceAt(&p.check, head.repo, head.sha)
		var answer checkStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			if bucket != nil {
				answer, err = bridgeCIAnswer(ctx, head.resultStore, *bucket, p.check, p.name, r.at, head.ciMap, head.keepExpired, true, nil, lineWords{}, ciCaseReadFailed)
			} else {
				answer, err = eventBridgeCIAnswer(ctx, head.resultStore, verified, selection, byID, p.check, p.name, r.at, true, nil, lineWords{}, ciCaseReadFailed)
			}
			if err != nil {
				bridgeErr = errors.Join(bridgeErr, err)
				answer = bridgeUnread(p.check, p.name, r.at, "Dispatch could not preserve the named job's authority.", lineWords{})
			} else {
				answer = checkStatesBridgeAnswer(answer, hasFallback, p.check, p.name, r.at, lineWords{})
			}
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
	return answers, bridgeErr
}

func checkStatesListenerCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, ciWholeReads, error) {
	read, mapUnread, err := checkStatesReadOf(head)
	if len(read.proved) == 0 || err != nil {
		return mapUnread, ciExpiry{}, ciWholeReads{}, err
	}
	var expiry ciExpiry
	owner, name, named := strings.Cut(head.repo, "/")
	if !named {
		err := fmt.Errorf("the repository %q names no owner", head.repo)
		return read.unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", read.subject, head.sha, err)), expiry, ciWholeReads{}, err
	}
	if records == nil {
		return read.unread(fmt.Sprintf("Dispatch runs with no CI bucket, so it holds no record of %s at %s.", read.subject, head.sha)), expiry, ciWholeReads{}, nil
	}
	reads, recordFailures := readCIRecords(ctx, records, owner, name, read.numbers, head.sha)
	failed := ciRecordFailureErr(recordFailures)
	var overflowed error
	held := make(map[int]cistore.State, len(reads))
	deadlines := make(map[int]prExpiry, len(reads))
	for _, recordRead := range reads {
		switch {
		case recordRead.overflow != nil:
			deadlines[recordRead.number] = prExpiry{earliest: recordRead.overflow.ExpiresAt, latest: recordRead.overflow.LastExpiresAt, multiKey: recordRead.overflow.MultiKey}
			if overflowed == nil {
				overflowed = recordRead.overflow
			}
		case recordRead.held:
			deadlines[recordRead.number] = prExpiry{earliest: recordRead.state.ExpiresAt, latest: recordRead.state.LastExpiresAt, multiKey: recordRead.state.MultiKey}
			held[recordRead.number] = recordRead.state
		}
	}
	for _, pr := range head.pullRequests {
		deadline, found := deadlines[pr.number]
		if !found {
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
		return read.unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", read.subject, head.sha, failed)), expiry, ciWholeReads{}, failed
	case overflowed != nil:
		return read.unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", read.subject, head.sha)), expiry, ciWholeReads{}, overflowed
	}
	recorded := ciRecordedHeadOf(reads)
	names := read.names()
	selected, byID := ciSelectRecorded(recorded, head.ciMap, names, read.current, read.at)
	if len(held) == 0 {
		detail := ciRecordNote(read.at, read.numbers, false, recorded, nil)
		for _, name := range names {
			selected[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}
		}
		bucket := headCIRecordsOf(reads, nil)
		answers, bridgeErr := read.answers(ctx, head, false, &bucket, selected, byID, nil)
		return answers, expiry, ciWholeReads{}, bridgeErr
	}
	needsRead := !recorded.RunsWhole || slices.ContainsFunc(names, func(name string) bool { return len(selected[name].Missing) > 0 })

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
	bucket := headCIRecordsOf(reads, nil)
	var failures map[string]cichecks.FailedRuns
	if read.current && recorded.RunsWhole {
		input, _ := ciRecordedSelectionInput(recorded, head.ciMap, names, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	answers, bridgeErr := read.answers(ctx, head, false, &bucket, selected, byID, failures)
	return answers, expiry, whole, bridgeErr
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead) (map[string]checkStateCI, error) {
	read, mapUnread, err := checkStatesReadOf(head)
	if len(read.proved) == 0 || err != nil {
		return mapUnread, err
	}
	recorded, err := evidence.Read(ctx, head.repo, head.sha)
	if err != nil {
		return read.unread(text.HeadRunes(ciRecordUnreadDetail(read.subject, head.sha, err), ciUnreadDetailRunes)), err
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
	return read.answers(ctx, head, eventAbsenceVerified(recorded), nil, selected, byID, failures)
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

type ciRecordedHead struct {
	Found      bool
	Overflowed bool
	RunsWhole  bool
	Runs       []cichecks.Run
	Suites     map[int64]cichecks.Suite
	HeldSuites map[int64]bool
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

type ciRecordFailure struct {
	number int
	err    error
}

func ciRecordFailureErr(failures []ciRecordFailure) error {
	switch len(failures) {
	case 0:
		return nil
	case 1:
		return failures[0].err
	}
	errs := make([]error, len(failures))
	for index, failure := range failures {
		errs[index] = failure.err
	}
	return errors.Join(errs...)
}

func readCIRecords(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) ([]ciRecordRead, []ciRecordFailure) {
	if records == nil {
		return nil, nil
	}
	reads := make([]ciRecordRead, 0, len(numbers))
	var failures []ciRecordFailure
	for _, number := range numbers {
		state, held, err := records.Head(ctx, owner, repo, strconv.Itoa(number), sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			reads = append(reads, ciRecordRead{number: number, overflow: overflow})
		case err != nil:
			failures = append(failures, ciRecordFailure{number: number, err: err})
		default:
			reads = append(reads, ciRecordRead{number: number, state: state, held: held})
		}
	}
	return reads, failures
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
func verifiedCIRecord(state *cistore.State) bool {
	return !state.Overflowed && state.RunsWhole && state.SettledHash != "" && state.SettledHash == state.Hash()
}
func listenerAbsenceVerified(reads []ciRecordRead) bool {
	if len(reads) == 0 {
		return false
	}
	for _, read := range reads {
		if !read.held || read.overflow != nil {
			return false
		}
		if len(read.state.HeadRecords) == 0 {
			if !verifiedCIRecord(&read.state) {
				return false
			}
		} else {
			for i := range read.state.HeadRecords {
				if !verifiedCIRecord(&read.state.HeadRecords[i]) {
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

func bridgeUnreadCase(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words lineWords, unreadCase string) checkStateCI {
	return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateUnread, unreadCase, detail, words)}
}

const ciCaseFailure = string(cievidence.ConclusionFailure)

func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}

func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, started); err == nil {
		return at
	}
	return observed
}
