package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func combineCIAnswers(into, answers map[string]checkkit.CheckStateCI) {
	for check, answer := range answers {
		if prior, held := into[check]; held {
			answer = checkkit.CombineCIAnswer(prior, answer)
		}
		into[check] = answer
	}
}

func combineFormerCIFailures(into, former map[string]checkkit.CheckStateCI) {
	for check, failure := range former {
		current := into[check]
		if current.Ci == nil || current.Ci.State != model.CIStatePass {
			into[check] = checkkit.CombineCIAnswer(current, failure)
		}
	}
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

// ciWholeReads is what a read says of each pull request row's whole-read request: ask a new one,
// clear the one that stands, or keep it (keep), where the request that stands is still the repair
// of a record this read found incomplete.
type ciWholeReads struct {
	ask, keep []checkStatePRRow
	clear     []checkStateAnsweredRead
	scoped    map[checkStatePRRow][]delivery.ScopedCIWholeRead
}

type checkStateAnsweredRead struct {
	checkStatePRRow
	asks       int64
	recordRepo string
}

type checkStatesRead struct {
	proved      []checkStatesProved
	at          delivery.NewestHead
	subject     string
	current     bool
	numbers     []int
	failureOnly bool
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

func (r checkStatesRead) unread(detail string) map[string]checkkit.CheckStateCI {
	answers := make(map[string]checkkit.CheckStateCI, len(r.proved))
	for _, p := range r.proved {
		ci, _ := checkkit.CiAnswerOfSelection(p.check, p.name, r.at, cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}, nil, checkkit.LineWords{}, checkkit.CiCaseReadFailed)
		answers[p.check.BlockID] = checkkit.CheckStateCI{Ci: ci}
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

// answers is the CI answer of each check of r at head from the selection of its job in record's CI
// record. Its verified fallback can use a result stored under that record or the commit repository.
func (r checkStatesRead) answers(ctx context.Context, head checkkit.CheckStateHead, record string, verified bool, bucket *checkkit.HeadCIRecords, selected map[string]cichecks.Answer, byID map[int64]*core.CiRun, failures map[string]cichecks.FailedRuns) (map[string]checkkit.CheckStateCI, error) {
	answers := make(map[string]checkkit.CheckStateCI, len(r.proved))
	var failed []error
	for _, p := range r.proved {
		check := p.check
		selection := selected[p.name]
		if r.failureOnly {
			if failure := checkkit.CountedCIFailure(selection); failure.Id != 0 && !cichecks.IsWholeSuiteJob(p.name) {
				ci, result := checkkit.CiAnswerOfSelection(check, p.name, r.at, selection, byID, checkkit.LineWords{}, checkkit.CiCaseReadFailed)
				answer := checkkit.CheckStateCI{Ci: ci, Result: result, Failure: failure, RecordRepos: checkkit.CiAbsenceRepos(head.Repo, record)}
				answers[check.BlockID] = checkStatesBridgeAnswer(answer, false, check, p.name, r.at, checkkit.LineWords{})
			}
			continue
		}
		hasFallback := checkkit.HasCIAbsenceAt(&check, head.Repo, head.Sha, record)
		var answer checkkit.CheckStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			if bucket != nil {
				recordHead := r.at
				recordHead.Repo = record
				answer, err = checkkit.BridgeCIAnswer(ctx, head.ResultStore, *bucket, check, p.name, r.at, recordHead, head.CiMap, head.KeepExpired, true, nil, checkkit.LineWords{}, checkkit.CiCaseReadFailed)
			} else {
				answer, err = checkkit.EventBridgeCIAnswer(ctx, head.ResultStore, verified, selection, byID, check, p.name, r.at, record, true, nil, checkkit.LineWords{}, checkkit.CiCaseReadFailed)
			}
			if err != nil {
				failed = append(failed, fmt.Errorf("read the authority of job %s at %s %s: %w", p.name, r.subject, head.Sha, err))
				continue
			}
			answer = checkStatesBridgeAnswer(answer, hasFallback, check, p.name, r.at, checkkit.LineWords{})
		} else {
			ci, result := checkkit.CiAnswerOfSelection(check, p.name, r.at, selection, byID, checkkit.LineWords{}, checkkit.CiCaseReadFailed)
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answer = checkkit.CheckStateCI{Ci: ci, Result: result, Failure: checkkit.CountedCIFailure(selection)}
		}
		answer.FailedJobs = failures[p.name]
		answer.Missing = bucket != nil && bucket.Missing
		answer.RecordRepos = checkkit.CiAbsenceRepos(head.Repo, record)
		answers[check.BlockID] = answer
	}
	return answers, errors.Join(failed...)
}

func (r checkStatesRead) persistFailures(ctx context.Context, head checkkit.CheckStateHead, answers map[string]checkkit.CheckStateCI) error {
	var failed []error
	for _, p := range r.proved {
		answer := answers[p.check.BlockID]
		if err := answer.PersistFailure(ctx, head.ResultStore, &p.check, head.Sha); err != nil {
			failed = append(failed, fmt.Errorf("store supersession for check %s at %s %s: %w", p.check.BlockID, head.Repo, head.Sha, err))
		}
	}
	return errors.Join(failed...)
}

// checkStatesListenerCIAt reads the listener's record selected for each check. Where the record
// is partial, it asks the CI reconcile to read the selected pull request's own key.
func checkStatesListenerCIAt(ctx context.Context, records delivery.CIRecords, head checkkit.CheckStateHead) (map[string]checkkit.CheckStateCI, ciExpiry, ciWholeReads, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, ciExpiry{}, ciWholeReads{}, nil
	}
	candidates, current := checkkit.CiRecordCandidates(head)
	listenerFact := checkkit.ListenerCIFacts(ctx, head.ResultStore, candidates)
	recordPulls := head.RecordPulls
	if recordPulls == nil {
		recordPulls = make(checkkit.CiRecordPullRequests)
		recordPulls.Add(head.Repo, head.Sha, head.PullRequests)
	}
	type recordGroup struct {
		record       delivery.NewestHead
		head         checkkit.CheckStateHead
		siblings     []checkkit.CiListenerSibling
		supplemental []checkkit.CheckStatePullRequest
		primary      bool
		failureOnly  bool
	}
	var groups []recordGroup
	recordRepos := make(map[checkStatePRRow][]string, len(head.PullRequests))
	answers := make(map[string]checkkit.CheckStateCI, len(head.Checks))
	for _, p := range read.proved {
		match := func(repo string, number int) bool { return checkStateCheckApplies(head, p.check.BlockID, repo, number) }
		eligible := slices.DeleteFunc(slices.Clone(candidates), func(pr delivery.NewestHead) bool {
			return !match(pr.Repo, pr.Number)
		})
		scope := checkkit.CiRepoScopeOf(p.check.CIRepo)
		choices := checkkit.SelectCIRecords(read.at, scope, eligible, nil, current, checkkit.ListenerCIFacts(ctx, head.ResultStore, eligible))
		if len(choices) == 0 {
			ci := checkkit.CiUnconcluded(p.check, p.name, &read.at, model.CIStateUnread, checkkit.CiCaseReadFailed, checkkit.CiScopedRecordMissing, checkkit.LineWords{})
			answers[p.check.BlockID] = checkkit.CheckStateCI{Ci: ci}
			continue
		}
		for i, record := range choices {
			pulls := recordPulls.ForChoice(record, head.PullRequests)
			primary := i == 0
			failureOnly := formerChoiceIsFailureOnly(choices[0], record, current)
			index := slices.IndexFunc(groups, func(group recordGroup) bool {
				return group.primary == primary && group.failureOnly == failureOnly && group.record == record.NewestHead &&
					slices.Equal(group.head.PullRequests, pulls) && slices.Equal(group.siblings, record.Siblings)
			})
			if index < 0 {
				at := head
				at.PullRequests, at.Checks = pulls, nil
				at.KeepExpired = head.KeepExpired || !slices.ContainsFunc(pulls, func(pr checkkit.CheckStatePullRequest) bool { return !pr.IsFormer })
				if !strings.EqualFold(record.Repo, head.Repo) {
					at.CiMap = head.CiMaps[refs.RepoKey(record.Repo)]
				}
				supplemental := record.SupplementalPullRequests(head.PullRequests)
				repoKey := refs.RepoKey(record.Repo)
				for _, rows := range [][]checkkit.CheckStatePullRequest{pulls, supplemental} {
					for _, pr := range rows {
						row := checkStatePRRow{repo: pr.RowRepo, number: pr.Number}
						if !slices.Contains(recordRepos[row], repoKey) {
							recordRepos[row] = append(recordRepos[row], repoKey)
						}
					}
				}
				index = len(groups)
				groups = append(groups, recordGroup{
					record: record.NewestHead, head: at, siblings: record.Siblings,
					supplemental: supplemental, primary: primary, failureOnly: failureOnly,
				})
			}
			groups[index].head.Checks = append(groups[index].head.Checks, p.check)
		}
	}
	var expiry ciExpiry
	var whole ciWholeReads
	var overflowed error
	var failed []error
	former := make(map[string]checkkit.CheckStateCI)
	for _, group := range groups {
		answersAtRecord, groupExpiry, groupWhole, err := checkStatesListenerRecordAt(ctx, records, group.head, group.record.Repo, group.supplemental, group.failureOnly)
		expiry = expiry.with(groupExpiry.withSharedRecordRows(head, group.record.Repo, recordRepos, listenerFact))
		if group.failureOnly && err != nil {
			continue
		}
		if !ciReadSettles(err) {
			combineCIAnswers(answers, answersAtRecord)
			failed = append(failed, err)
			continue
		}
		if err != nil && overflowed == nil {
			overflowed = err
		}
		if len(group.siblings) > 0 {
			at := checkStatesReadOf(group.head)
			failures, reads, err := checkkit.ReadListenerSiblingFailures(ctx, records, group.record, group.siblings, group.head.CiMap, at.names())
			aliasExpiry := ciExpiryOf(reads, group.supplemental)
			expiry = expiry.with(aliasExpiry.withSharedRecordRows(head, group.record.Repo, recordRepos, listenerFact))
			if err != nil && !group.failureOnly {
				failed = append(failed, err)
			}
			for _, p := range at.proved {
				if failure, found := failures[p.name]; found {
					answer := failure.Answer(p.check, p.name, at.at, checkkit.LineWords{})
					answer = checkStatesBridgeAnswer(answer, false, p.check, p.name, at.at, checkkit.LineWords{})
					answersAtRecord[p.check.BlockID] = checkkit.CombineCIAnswer(answersAtRecord[p.check.BlockID], answer)
				}
			}
		}
		if group.failureOnly {
			combineCIAnswers(former, answersAtRecord)
		} else {
			combineCIAnswers(answers, answersAtRecord)
		}
		if group.primary {
			whole = whole.with(groupWhole)
		}
	}
	combineFormerCIFailures(answers, former)
	// A clear yields to a request for the same read made in this settle: a row's own whole read to
	// its own ask or keep, a scoped read to a scoped ask of the same repository. A scoped ask of
	// another repository leaves the clear standing, as main's two rows kept their reads apart.
	whole.clear = slices.DeleteFunc(whole.clear, func(row checkStateAnsweredRead) bool {
		requests := whole.scoped[row.checkStatePRRow]
		if row.recordRepo != "" {
			return slices.ContainsFunc(requests, func(request delivery.ScopedCIWholeRead) bool {
				return strings.EqualFold(request.RecordRepo, row.recordRepo)
			})
		}
		return slices.Contains(whole.keep, row.checkStatePRRow) ||
			(len(requests) == 0 && slices.Contains(whole.ask, row.checkStatePRRow))
	})
	if err := read.persistFailures(ctx, head, answers); err != nil {
		failed = append(failed, err)
	}
	if err := errors.Join(failed...); err != nil {
		return nil, expiry, ciWholeReads{}, err
	}
	return answers, expiry, whole, overflowed
}

// with combines each pull's repair candidates for the stored scope check.
func (w ciWholeReads) with(other ciWholeReads) ciWholeReads {
	for _, row := range other.ask {
		if !slices.Contains(w.ask, row) {
			w.ask = append(w.ask, row)
		}
	}
	for row, requests := range other.scoped {
		for _, request := range requests {
			w.addScoped(row, request)
		}
	}
	for _, row := range other.clear {
		if !slices.Contains(w.clear, row) {
			w.clear = append(w.clear, row)
		}
	}
	for _, row := range other.keep {
		if !slices.Contains(w.keep, row) {
			w.keep = append(w.keep, row)
		}
	}
	return w
}

func (w *ciWholeReads) addScoped(row checkStatePRRow, request delivery.ScopedCIWholeRead) {
	if w.scoped == nil {
		w.scoped = make(map[checkStatePRRow][]delivery.ScopedCIWholeRead)
	}
	for i, held := range w.scoped[row] {
		if strings.EqualFold(held.RecordRepo, request.RecordRepo) {
			w.scoped[row][i].WebhookAt = max(held.WebhookAt, request.WebhookAt)
			return
		}
	}
	w.scoped[row] = append(w.scoped[row], request)
}

// with is e and other together: of a pull request both hold, the earlier of their earliest expiries
// that are set, the later of their latest, and multiKey where either holds it.
func (e ciExpiry) with(other ciExpiry) ciExpiry {
	for row, deadline := range other.byPR {
		if e.byPR == nil {
			e.byPR = make(map[checkStatePRRow]prExpiry, len(other.byPR))
		}
		held, found := e.byPR[row]
		if !found {
			e.byPR[row] = deadline
			continue
		}
		if held.earliest.IsZero() || !deadline.earliest.IsZero() && deadline.earliest.Before(held.earliest) {
			held.earliest = deadline.earliest
		}
		if deadline.latest.After(held.latest) {
			held.latest = deadline.latest
		}
		held.multiKey = held.multiKey || deadline.multiKey
		e.byPR[row] = held
	}
	return e
}

// withSharedRecordRows applies observed expiry to rows using the same listener key.
// Rows outside the selected groups use their default listener repository.
func (e ciExpiry) withSharedRecordRows(head checkkit.CheckStateHead, record string, recordRepos map[checkStatePRRow][]string, hasFact func(string) (bool, error)) ciExpiry {
	if len(e.byPR) == 0 {
		return e
	}
	byNumber := make(map[int]prExpiry, len(e.byPR))
	for row, deadline := range e.byPR {
		byNumber[row.number] = deadline
	}
	recordKey := refs.RepoKey(record)
	for _, pr := range head.PullRequests {
		row := checkStatePRRow{repo: pr.RowRepo, number: pr.Number}
		deadline, sharesNumber := byNumber[pr.Number]
		if _, held := e.byPR[row]; held || !sharesNumber {
			continue
		}
		repos := recordRepos[row]
		if len(repos) == 0 {
			candidate := delivery.NewestHead{Repo: cmp.Or(pr.RowRepo, head.Repo), HeadRepo: head.Repo, HeadSHA: head.Sha, Number: pr.Number}
			repos = []string{refs.RepoKey(candidate.CIRecordRepo(hasFact))}
		}
		if slices.Contains(repos, recordKey) {
			deadline.isFormer = pr.IsFormer
			e.byPR[row] = deadline
		}
	}
	return e
}

func ciExpiryOf(reads []checkkit.CiRecordRead, pulls []checkkit.CheckStatePullRequest) ciExpiry {
	deadlines := make(map[int]prExpiry, len(reads))
	for _, read := range reads {
		switch {
		case read.Overflow != nil:
			deadlines[read.Number] = prExpiry{earliest: read.Overflow.ExpiresAt, latest: read.Overflow.LastExpiresAt, multiKey: read.Overflow.MultiKey}
		case read.Held:
			deadlines[read.Number] = prExpiry{earliest: read.State.ExpiresAt, latest: read.State.LastExpiresAt, multiKey: read.State.MultiKey}
		}
	}
	var expiry ciExpiry
	for _, pr := range pulls {
		deadline, found := deadlines[pr.Number]
		if !found {
			continue
		}
		if expiry.byPR == nil {
			expiry.byPR = make(map[checkStatePRRow]prExpiry, len(pulls))
		}
		deadline.isFormer = pr.IsFormer
		expiry.byPR[checkStatePRRow{repo: pr.RowRepo, number: pr.Number}] = deadline
	}
	return expiry
}

// checkStatesListenerRecordAt is the CI answer of each check of head from the listener's CI record
// of record, the repository whose record the checks read (checkStatesListenerCIAt), at head's pull
// requests.
func checkStatesListenerRecordAt(ctx context.Context, records delivery.CIRecords, head checkkit.CheckStateHead, record string, supplemental []checkkit.CheckStatePullRequest, failureOnly bool) (map[string]checkkit.CheckStateCI, ciExpiry, ciWholeReads, error) {
	read := checkStatesReadOf(head)
	read.failureOnly = failureOnly
	var expiry ciExpiry
	if len(read.proved) == 0 {
		return nil, expiry, ciWholeReads{}, nil
	}
	if !strings.EqualFold(record, head.Repo) {
		read.subject = record + strings.TrimPrefix(read.subject, head.Repo)
	}
	owner, name, named := strings.Cut(record, "/")
	if !named {
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: the repository names no owner", read.subject, head.Sha)
	}
	if records == nil {
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: Dispatch runs with no CI bucket", read.subject, head.Sha)
	}
	reads, failed := checkkit.ReadCIRecords(ctx, records, owner, name, read.numbers, head.Sha)
	expiry = ciExpiryOf(reads, slices.Concat(head.PullRequests, supplemental))
	var overflowed error
	held := make(map[int]cistore.State, len(reads))
	for _, recordRead := range reads {
		switch {
		case recordRead.Overflow != nil:
			if overflowed == nil {
				overflowed = recordRead.Overflow
			}
		case recordRead.Held:
			held[recordRead.Number] = recordRead.State
		}
	}
	switch {
	case failed != nil:
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: %w", read.subject, head.Sha, failed)
	case overflowed != nil:
		return read.unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", read.subject, head.Sha)), expiry, ciWholeReads{}, overflowed
	}
	recorded := checkkit.CiRecordedHeadOf(reads)
	names := read.names()
	selected, byID := checkkit.CiSelectRecorded(recorded, head.CiMap, names, read.current, read.at)
	if failureOnly {
		answers, err := read.answers(ctx, head, record, false, nil, selected, byID, nil)
		return answers, expiry, ciWholeReads{}, err
	}
	if len(held) == 0 {
		place := read.at
		place.Repo = record
		detail := checkkit.CiRecordNote(place, read.numbers, false, recorded, nil)
		for _, name := range names {
			selected[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}
		}
		bucket := checkkit.HeadCIRecordsOf(reads, nil)
		answers, err := read.answers(ctx, head, record, false, &bucket, selected, byID, nil)
		return answers, expiry, ciWholeReads{}, err
	}
	needsRead := !recorded.RunsWhole || slices.ContainsFunc(names, func(name string) bool { return len(selected[name].Missing) > 0 })

	var whole ciWholeReads
	for _, pr := range head.PullRequests {
		// Main's settle held no row its read of the issue's heads did not return, so it asked, kept
		// and cleared no whole read of it (OutsideMain).
		if pr.IsFormer || pr.OutsideMain {
			continue
		}
		state, found := held[pr.Number]
		settled := found && state.RunsWhole && state.HoldsEverySuite()
		row := checkStatePRRow{repo: pr.RowRepo, number: pr.Number}
		// A row keyed under another repository holds a scoped read per record repository, beside
		// its own whole read, as main held a whole read on each of the rows it kept: each is asked
		// and answered on its own. Its own whole read repairs one repository (OrdinaryRepo), so only
		// the group that reads that repository's record clears or keeps it, as any row's is (the
		// switch below); while it stands at this head, that group asks no scoped read of it.
		if row.repo != "" && !strings.EqualFold(row.repo, head.Repo) {
			ownRepo := strings.EqualFold(pr.OrdinaryRepo, record)
			ownStands := ownRepo && pr.WholeRead == head.Sha
			switch {
			case ownStands && settled:
				whole.clear = append(whole.clear, checkStateAnsweredRead{checkStatePRRow: row, asks: pr.WholeAsks})
			case ownStands && needsRead:
				whole.keep = append(whole.keep, row)
			}
			scope := pr.ScopedReads.Of(record)
			webhookAt := state.WebhookAt
			if state.Webhook && webhookAt == 0 {
				webhookAt = state.LastEventAt
			}
			switch {
			case scope.Repo != "" && !scope.Done:
				if settled {
					whole.clear = append(whole.clear, checkStateAnsweredRead{checkStatePRRow: row, asks: scope.Asks, recordRepo: scope.Repo})
				}
			case !settled && needsRead && !ownStands && (scope.Repo == "" || webhookAt > scope.WebhookAt):
				whole.ask = append(whole.ask, row)
				whole.addScoped(row, delivery.ScopedCIWholeRead{
					CIWholeRead: delivery.CIWholeRead{Repo: row.repo, Number: row.number, SHA: head.Sha},
					RecordRepo:  record, WebhookAt: webhookAt,
				})
			}
			continue
		}
		switch {
		case settled && pr.WholeRead == head.Sha:
			whole.clear = append(whole.clear, checkStateAnsweredRead{checkStatePRRow: row, asks: pr.WholeAsks})
		case !settled && needsRead && pr.WholeRead != head.Sha:
			whole.ask = append(whole.ask, row)
		case !settled && needsRead:
			// The request this group needs already stands at the head: another group's record is
			// complete, and its clear would delete the request before the reconcile reads this one.
			whole.keep = append(whole.keep, row)
		}
	}
	bucket := checkkit.HeadCIRecordsOf(reads, nil)
	var failures map[string]cichecks.FailedRuns
	if read.current && recorded.RunsWhole {
		input, _ := checkkit.CiRecordedSelectionInput(recorded, head.CiMap, names, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	answers, err := read.answers(ctx, head, record, false, &bucket, selected, byID, failures)
	return answers, expiry, whole, err
}

// checkStatesCIAt is the CI answer of each check at head from Dispatch's CI record. A check reads
// the record checkStatesRecordRepos names. A parent's record needs check evidence for the commit.
// Each check's answer stays at the head's commit repository.
func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkkit.CheckStateHead) (map[string]checkkit.CheckStateCI, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, nil
	}
	known := map[string]bool{}
	hasFact := func(repo string) (bool, error) {
		if fact, held := known[refs.RepoKey(repo)]; held {
			return fact, nil
		}
		fact, err := checkkit.ParentCheckEvidence(ctx, evidence, repo, head.Sha)
		if err != nil {
			return true, err
		}
		known[refs.RepoKey(repo)] = fact
		return fact, nil
	}
	repos, byRepo := checkStatesRecordRepos(head, read, hasFact)
	answers := make(map[string]checkkit.CheckStateCI, len(read.proved))
	former := make(map[string]checkkit.CheckStateCI)
	var failed []error
	for _, choice := range repos {
		repo := choice.repo
		at := head
		at.Checks = byRepo[choice]
		if repo == "" {
			maps.Copy(answers, checkStatesReadOf(at).unread(checkkit.CiScopedRecordMissing))
			continue
		}
		ciMap := head.CiMap
		if !strings.EqualFold(repo, head.Repo) {
			ciMap = head.CiMaps[refs.RepoKey(repo)]
		}
		groupRead := checkStatesReadOf(at)
		if choice.failureOnly {
			groupRead.current, groupRead.failureOnly = false, true
		}
		group, err := checkStatesCIRecordAt(ctx, evidence, dispatch, at, groupRead, repo, ciMap)
		if choice.failureOnly {
			combineCIAnswers(former, group)
		} else {
			combineCIAnswers(answers, group)
		}
		if err != nil && !choice.failureOnly {
			failed = append(failed, err)
		}
	}
	combineFormerCIFailures(answers, former)
	// Store the failures each check proved even when a different check could not finish.
	if err := read.persistFailures(ctx, head, answers); err != nil {
		failed = append(failed, err)
	}
	if err := errors.Join(failed...); err != nil {
		return nil, err
	}
	return answers, nil
}

type checkStatesRecordRepo struct {
	repo        string
	failureOnly bool
}

func checkStatesRecordRepos(head checkkit.CheckStateHead, read checkStatesRead, hasFact func(string) (bool, error)) (repos []checkStatesRecordRepo, byRepo map[checkStatesRecordRepo][]displaymodel.CheckBlock) {
	candidates, current := checkkit.CiRecordCandidates(head)
	byRepo = map[checkStatesRecordRepo][]displaymodel.CheckBlock{}
	add := func(repo checkStatesRecordRepo, check displaymodel.CheckBlock) {
		if _, held := byRepo[repo]; !held {
			repos = append(repos, repo)
		}
		byRepo[repo] = append(byRepo[repo], check)
	}
	for _, p := range read.proved {
		applies := func(pr delivery.NewestHead) bool {
			return checkStateCheckApplies(head, p.check.BlockID, pr.Repo, pr.Number)
		}
		records := checkkit.SelectCIRecords(read.at, checkkit.CiRepoScopeOf(p.check.CIRepo), candidates, applies, current, hasFact)
		if len(records) == 0 {
			add(checkStatesRecordRepo{}, p.check)
			continue
		}
		for _, record := range records {
			add(checkStatesRecordRepo{repo: record.Repo, failureOnly: formerChoiceIsFailureOnly(records[0], record, current)}, p.check)
		}
	}
	return repos, byRepo
}

func formerChoiceIsFailureOnly(first, choice checkkit.CiRecordChoice, current func(delivery.NewestHead) bool) bool {
	return len(first.Rows) > 0 && len(choice.Rows) > 0 && current(first.Rows[0]) && !current(choice.Rows[0])
}

func checkStateCheckApplies(head checkkit.CheckStateHead, check, repo string, number int) bool {
	return head.PullChecks == nil || slices.ContainsFunc(head.PullChecks, func(pull workflowstore.PullCheckScope) bool {
		return pull.Number == number && strings.EqualFold(cmp.Or(pull.Repository, head.Repo), repo) &&
			slices.Contains(pull.Checks, check)
	})
}

// checkStatesCIRecordAt is the CI answer of each check of read at head from the CI record of
// record, read with ciMap, that repository's CI map.
func checkStatesCIRecordAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkkit.CheckStateHead, read checkStatesRead, record string, ciMap cichecks.Map) (map[string]checkkit.CheckStateCI, error) {
	recorded, err := evidence.Read(ctx, record, head.Sha)
	if err != nil {
		subject := read.subject
		if !strings.EqualFold(record, head.Repo) {
			subject = record
		}
		return nil, fmt.Errorf("read the CI record of %s at %s: %w", subject, head.Sha, err)
	}
	names := read.names()
	selected, byID := checkkit.CiSelect(recorded, dispatch, ciMap, names, read.current, read.at)
	var failures map[string]cichecks.FailedRuns
	if read.current && slices.ContainsFunc(recorded.Runs, func(run cievidence.CheckRun) bool {
		return string(run.Status) == checkkit.CiRunCompleted && run.Conclusion.Class() == cievidence.ClassFail
	}) {
		observed := recorded
		if slices.ContainsFunc(observed.Missing, incompleteCISuite) {
			observed.Missing = slices.DeleteFunc(slices.Clone(observed.Missing), incompleteCISuite)
		}
		input, _ := checkkit.CiSelectionInput(observed, dispatch, ciMap, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	answers, err := read.answers(ctx, head, record, checkkit.EventAbsenceVerified(recorded), nil, selected, byID, failures)
	if !recorded.Known {
		for key, answer := range answers {
			answer.Missing = true
			answers[key] = answer
		}
	}
	return answers, err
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

func checkStatesBridgeAnswer(answer checkkit.CheckStateCI, hasFallback bool, check displaymodel.CheckBlock, name string, at delivery.NewestHead, words checkkit.LineWords) checkkit.CheckStateCI {
	if answer.Ci != nil {
		if answer.Ci.State == model.CIStateFail && !cicase.Ended(answer.Ci.Case) {
			answer.Ci.Case = ciCaseFailure
		}
		return answer
	}
	if hasFallback {
		answer.Fallback = true
	} else {
		answer.Ci = checkkit.CiUnconcluded(check, name, &at, model.CIStateNoResult, checkkit.CiCaseAbsent, checkkit.WholeCIJobAbsentText, words)
	}
	return answer
}

const ciCaseFailure = string(cievidence.ConclusionFailure)

func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}
