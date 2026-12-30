//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

import (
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	ask   []checkStatePRRow
	clear []checkStateAnsweredRead
}

type checkStateAnsweredRead struct {
	checkStatePRRow
	asks int64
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

func (r checkStatesRead) unread(detail string) map[string]core.CheckStateCI {
	answers := make(map[string]core.CheckStateCI, len(r.proved))
	for _, p := range r.proved {
		ci, _ := core.CiAnswerOfSelection(p.check, p.name, r.at, cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}, nil, core.LineWords{}, core.CiCaseReadFailed)
		answers[p.check.BlockID] = core.CheckStateCI{Ci: ci}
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

func (r checkStatesRead) answers(ctx context.Context, head core.CheckStateHead, verified bool, bucket *core.HeadCIRecords, selected map[string]cichecks.Answer, byID map[int64]*core.CiRun, failures map[string]cichecks.FailedRuns) (map[string]core.CheckStateCI, error) {
	answers := make(map[string]core.CheckStateCI, len(r.proved))
	var failed []error
	for _, p := range r.proved {
		selection := selected[p.name]
		hasFallback := core.HasCIAbsenceAt(&p.check, head.Repo, head.Sha)
		var answer core.CheckStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			if bucket != nil {
				answer, err = core.BridgeCIAnswer(ctx, head.ResultStore, *bucket, p.check, p.name, r.at, head.CiMap, head.KeepExpired, true, nil, core.LineWords{}, core.CiCaseReadFailed)
			} else {
				answer, err = core.EventBridgeCIAnswer(ctx, head.ResultStore, verified, selection, byID, p.check, p.name, r.at, true, nil, core.LineWords{}, core.CiCaseReadFailed)
			}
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

func checkStatesListenerCIAt(ctx context.Context, records delivery.CIRecords, head core.CheckStateHead) (map[string]core.CheckStateCI, ciExpiry, ciWholeReads, error) {
	read := checkStatesReadOf(head)
	var expiry ciExpiry
	if len(read.proved) == 0 {
		return nil, expiry, ciWholeReads{}, nil
	}
	owner, name, named := strings.Cut(head.Repo, "/")
	if !named {
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: the repository names no owner", read.subject, head.Sha)
	}
	if records == nil {
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: Dispatch runs with no CI bucket", read.subject, head.Sha)
	}
	reads, failed := core.ReadCIRecords(ctx, records, owner, name, read.numbers, head.Sha)
	var overflowed error
	held := make(map[int]cistore.State, len(reads))
	deadlines := make(map[int]prExpiry, len(reads))
	for _, recordRead := range reads {
		switch {
		case recordRead.Overflow != nil:
			deadlines[recordRead.Number] = prExpiry{earliest: recordRead.Overflow.ExpiresAt, latest: recordRead.Overflow.LastExpiresAt, multiKey: recordRead.Overflow.MultiKey}
			if overflowed == nil {
				overflowed = recordRead.Overflow
			}
		case recordRead.Held:
			deadlines[recordRead.Number] = prExpiry{earliest: recordRead.State.ExpiresAt, latest: recordRead.State.LastExpiresAt, multiKey: recordRead.State.MultiKey}
			held[recordRead.Number] = recordRead.State
		}
	}
	for _, pr := range head.PullRequests {
		deadline, found := deadlines[pr.Number]
		if !found {
			continue
		}
		if expiry.byPR == nil {
			expiry.byPR = make(map[checkStatePRRow]prExpiry, len(head.PullRequests))
		}
		deadline.isFormer = pr.IsFormer
		expiry.byPR[checkStatePRRow{repo: pr.RowRepo, number: pr.Number}] = deadline
	}
	switch {
	case failed != nil:
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: %w", read.subject, head.Sha, failed)
	case overflowed != nil:
		return read.unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", read.subject, head.Sha)), expiry, ciWholeReads{}, overflowed
	}
	recorded := core.CiRecordedHeadOf(reads)
	names := read.names()
	selected, byID := core.CiSelectRecorded(recorded, head.CiMap, names, read.current, read.at)
	if len(held) == 0 {
		detail := core.CiRecordNote(read.at, read.numbers, false, recorded, nil)
		for _, name := range names {
			selected[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}
		}
		bucket := core.HeadCIRecordsOf(reads, nil)
		answers, err := read.answers(ctx, head, false, &bucket, selected, byID, nil)
		return answers, expiry, ciWholeReads{}, err
	}
	needsRead := !recorded.RunsWhole || slices.ContainsFunc(names, func(name string) bool { return len(selected[name].Missing) > 0 })

	var whole ciWholeReads
	for _, pr := range head.PullRequests {
		if pr.IsFormer {
			continue
		}
		state, found := held[pr.Number]
		settled := found && state.RunsWhole && state.HoldsEverySuite()
		row := checkStatePRRow{repo: pr.RowRepo, number: pr.Number}
		switch {
		case settled && pr.WholeRead == head.Sha:
			whole.clear = append(whole.clear, checkStateAnsweredRead{checkStatePRRow: row, asks: pr.WholeAsks})
		case !settled && needsRead && pr.WholeRead != head.Sha:
			whole.ask = append(whole.ask, row)
		}
	}
	bucket := core.HeadCIRecordsOf(reads, nil)
	var failures map[string]cichecks.FailedRuns
	if read.current && recorded.RunsWhole {
		input, _ := core.CiRecordedSelectionInput(recorded, head.CiMap, names, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	answers, err := read.answers(ctx, head, false, &bucket, selected, byID, failures)
	return answers, expiry, whole, err
}

func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head core.CheckStateHead) (map[string]core.CheckStateCI, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, nil
	}
	recorded, err := evidence.Read(ctx, head.Repo, head.Sha)
	// A pending receipt may belong to another repository. Applying it might never
	// owe this issue another settlement, so keep a retry for this read.
	if err == nil && slices.ContainsFunc(recorded.Missing, func(gap cievents.Gap) bool {
		return gap.Reason == cievents.GapCIReceiptsUnprocessed
	}) {
		err = errors.New("Dispatch has not processed every CI receipt stored at the broker")
	}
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
	return read.answers(ctx, head, core.EventAbsenceVerified(recorded), nil, selected, byID, failures)
}

func incompleteCISuite(gap cievents.Gap) bool {
	switch gap.Reason {
	case cievents.GapSuiteRunning, cievents.GapSuiteMissing, cievents.GapSuiteShort:
		return true
	default:
		return false
	}
}

func ciRecordReadsCounted(ctx context.Context) (context.Context, func() (listings, gets int64)) {
	counted, count := cistore.WithReadCount(ctx)
	return counted, func() (int64, int64) { return count.Listings(), count.Gets() }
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

func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}
