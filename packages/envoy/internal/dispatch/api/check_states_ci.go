//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package api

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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// checkStateHead is one head the settler reads CI at: repo is its commit repository, ciMap that
// repository's CI map, and ciMaps every CI map the settler read, keyed by refs.RepoKey, of which a
// read of a parent's CI record takes the parent's (checkStatesCIAt, checkStatesListenerCIAt).
type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	pullChecks   []workflowstore.PullCheckScope
	recordPulls  ciRecordPullRequests
	ciMap        cichecks.Map
	ciMaps       map[string]cichecks.Map
	keepExpired  bool
	resultStore  *store.Pool
}

type checkStatePullRequest struct {
	number    int
	branch    string
	headRef   string
	isFormer  bool
	rowRepo   string
	wholeRead string
	wholeAsks int64
}

type ciRecordPullRequests map[ciHeadKey][]checkStatePullRequest

func (r ciRecordPullRequests) add(repo, sha string, pulls []checkStatePullRequest) {
	for _, pr := range pulls {
		key := ciHeadKeyOf(cmp.Or(pr.rowRepo, repo), sha)
		r[key] = append(r[key], pr)
	}
}

func (r ciRecordPullRequests) at(record delivery.NewestHead, aliases []checkStatePullRequest) []checkStatePullRequest {
	pulls := r[ciHeadKeyOf(record.Repo, record.HeadSHA)]
	withAlias := pulls
	for _, pr := range aliases {
		if pr.number == record.Number && pr.rowRepo != "" && !strings.EqualFold(pr.rowRepo, record.Repo) {
			if len(withAlias) == len(pulls) {
				withAlias = slices.Clone(pulls)
			}
			withAlias = append(withAlias, pr)
		}
	}
	return withAlias
}

func (r ciRecordPullRequests) forChoice(record ciRecordChoice, pulls []checkStatePullRequest) []checkStatePullRequest {
	at := record.NewestHead
	var aliases []checkStatePullRequest
	if record.alias.Repo != "" {
		at.Number = record.alias.Number
		for _, pr := range pulls {
			if pr.number == at.Number && strings.EqualFold(pr.rowRepo, record.alias.Repo) {
				aliases = append(aliases, pr)
			}
		}
	}
	return r.at(at, aliases)
}

type checkStateCI struct {
	ci            *model.CheckCI
	result        *displaymodel.CheckResult
	fallback      bool
	fallbackRepos []string
	recordRepos   []string
	failure       ciSupersedingRun
	missing       bool
	failedJobs    cichecks.FailedRuns
	cannotDecide  cichecks.Answer
}

func (a checkStateCI) priority() int {
	switch {
	case a.missing:
		return 0
	case a.ci == nil:
		return 1
	case a.ci.State == model.CIStatePass:
		return 2
	case a.ci.State == model.CIStateFail:
		return 5
	case a.ci.State == model.CIStateUnread:
		return 4
	default:
		return 3
	}
}

func combineCIAnswer(a, b checkStateCI) checkStateCI {
	if b.priority() > a.priority() {
		a, b = b, a
	}
	if a.ci == nil && b.ci == nil {
		a.fallbackRepos = mergeCIRepoKeys(a.fallbackRepos, b.fallbackRepos)
	}
	a.recordRepos = mergeCIRepoKeys(a.recordRepos, b.recordRepos)
	if b.failure.id > a.failure.id {
		a.failure = b.failure
	}
	if len(a.failedJobs.IDs) == 0 {
		a.failedJobs = b.failedJobs
	} else if len(b.failedJobs.IDs) > 0 {
		a.failedJobs.IDs = slices.Clone(a.failedJobs.IDs)
		for _, id := range b.failedJobs.IDs {
			if !slices.Contains(a.failedJobs.IDs, id) {
				a.failedJobs.IDs = append(a.failedJobs.IDs, id)
			}
		}
	}
	return a
}

func mergeCIRepoKeys(keys, more []string) []string {
	merged := keys
	for _, repo := range more {
		if slices.Contains(merged, repo) {
			continue
		}
		if len(merged) == len(keys) {
			merged = slices.Clone(keys)
		}
		merged = append(merged, repo)
	}
	return merged
}

func combineCIAnswers(into, answers map[string]checkStateCI) {
	for check, answer := range answers {
		if prior, held := into[check]; held {
			answer = combineCIAnswer(prior, answer)
		}
		into[check] = answer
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

// answers is the CI answer of each check of r at head from the selection of its job in record's CI
// record. Its verified fallback can use a result stored under that record or the commit repository.
func (r checkStatesRead) answers(ctx context.Context, head checkStateHead, record string, verified bool, bucket *headCIRecords, selected map[string]cichecks.Answer, byID map[int64]*ciRun, failures map[string]cichecks.FailedRuns) (map[string]checkStateCI, error) {
	answers := make(map[string]checkStateCI, len(r.proved))
	var failed []error
	for _, p := range r.proved {
		check := p.check
		selection := selected[p.name]
		hasFallback := hasCIAbsenceAt(&check, head.repo, head.sha, record)
		var answer checkStateCI
		if hasFallback || cichecks.IsWholeSuiteJob(p.name) {
			var err error
			if bucket != nil {
				recordHead := r.at
				recordHead.Repo = record
				answer, err = bridgeCIAnswer(ctx, head.resultStore, *bucket, check, p.name, r.at, recordHead, head.ciMap, head.keepExpired, true, nil, lineWords{}, ciCaseReadFailed)
			} else {
				answer, err = eventBridgeCIAnswer(ctx, head.resultStore, verified, selection, byID, check, p.name, r.at, record, true, nil, lineWords{}, ciCaseReadFailed)
			}
			if err != nil {
				failed = append(failed, fmt.Errorf("read the authority of job %s at %s %s: %w", p.name, r.subject, head.sha, err))
				continue
			}
			answer = checkStatesBridgeAnswer(answer, hasFallback, check, p.name, r.at, lineWords{})
		} else {
			ci, result := ciAnswerOfSelection(check, p.name, r.at, selection, byID, lineWords{}, ciCaseReadFailed)
			if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
				ci.Case = ciCaseFailure
			}
			answer = checkStateCI{ci: ci, result: result, failure: countedCIFailure(selection)}
		}
		answer.failedJobs = failures[p.name]
		answer.missing = bucket != nil && bucket.missing
		answer.recordRepos = ciAbsenceRepos(head.repo, record)
		answers[check.BlockID] = answer
	}
	if len(failed) > 0 {
		return nil, errors.Join(failed...)
	}
	return answers, nil
}

func (r checkStatesRead) persistFailures(ctx context.Context, head checkStateHead, answers map[string]checkStateCI) error {
	for _, p := range r.proved {
		answer := answers[p.check.BlockID]
		if answer.failure.id == 0 {
			continue
		}
		for _, repo := range answer.recordRepos {
			if !hasCIAbsenceAt(&p.check, repo, head.sha) {
				continue
			}
			if err := markCISupersession(ctx, head.resultStore, &p.check, repo, head.sha, answer.failure); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkStatesListenerCIAt reads the listener's record selected for each check. Where the record
// is partial, it asks the CI reconcile to read the selected pull request's own key.
func checkStatesListenerCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, ciWholeReads, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, ciExpiry{}, ciWholeReads{}, nil
	}
	candidates, current := ciRecordCandidates(head)
	recordPulls := head.recordPulls
	if recordPulls == nil {
		recordPulls = make(ciRecordPullRequests)
		recordPulls.add(head.repo, head.sha, head.pullRequests)
	}
	type recordGroup struct {
		record   delivery.NewestHead
		head     checkStateHead
		siblings []ciListenerSibling
		primary  bool
	}
	var groups []recordGroup
	answers := make(map[string]checkStateCI, len(head.checks))
	for _, p := range read.proved {
		match := func(repo string, number int) bool { return head.checkApplies(p.check.BlockID, repo, number) }
		eligible := slices.DeleteFunc(slices.Clone(candidates), func(pr delivery.NewestHead) bool {
			return !match(pr.Repo, pr.Number)
		})
		scope := ciRepoScope(p.check)
		choices := selectCIRecords(read.at, scope, eligible, nil, current, listenerCIFacts(ctx, head.resultStore, eligible))
		choices = checkStateRecordChoices(choices, current)
		if len(choices) == 0 {
			ci := ciUnconcluded(p.check, p.name, &read.at, model.CIStateUnread, ciCaseReadFailed, ciScopedRecordMissing, lineWords{})
			answers[p.check.BlockID] = checkStateCI{ci: ci}
			continue
		}
		for i, record := range choices {
			pulls := recordPulls.forChoice(record, head.pullRequests)
			primary := i == 0
			index := slices.IndexFunc(groups, func(group recordGroup) bool {
				return group.primary == primary && group.record == record.NewestHead &&
					slices.Equal(group.head.pullRequests, pulls) && slices.Equal(group.siblings, record.siblings)
			})
			if index < 0 {
				at := head
				at.pullRequests, at.checks = pulls, nil
				at.keepExpired = head.keepExpired || !slices.ContainsFunc(pulls, func(pr checkStatePullRequest) bool { return !pr.isFormer })
				if !strings.EqualFold(record.Repo, head.repo) {
					at.ciMap = head.ciMaps[refs.RepoKey(record.Repo)]
				}
				index = len(groups)
				groups = append(groups, recordGroup{record: record.NewestHead, head: at, siblings: record.siblings, primary: primary})
			}
			groups[index].head.checks = append(groups[index].head.checks, p.check)
		}
	}
	var expiry ciExpiry
	var whole ciWholeReads
	var overflowed error
	for _, group := range groups {
		answersAtRecord, groupExpiry, groupWhole, err := checkStatesListenerRecordAt(ctx, records, group.head, group.record.Repo)
		expiry = expiry.with(groupExpiry)
		if !ciReadSettles(err) {
			return nil, expiry, ciWholeReads{}, err
		}
		if err != nil && overflowed == nil {
			overflowed = err
		}
		if len(group.siblings) > 0 {
			at := checkStatesReadOf(group.head)
			failures, err := readListenerSiblingFailures(ctx, records, group.record, group.siblings, group.head.ciMap, at.names())
			if err != nil {
				return nil, expiry, ciWholeReads{}, err
			}
			for _, p := range at.proved {
				if failure, found := failures[p.name]; found {
					answer := failure.answer(p.check, p.name, at.at, lineWords{})
					answer = checkStatesBridgeAnswer(answer, false, p.check, p.name, at.at, lineWords{})
					answersAtRecord[p.check.BlockID] = combineCIAnswer(answersAtRecord[p.check.BlockID], answer)
				}
			}
		}
		combineCIAnswers(answers, answersAtRecord)
		if group.primary {
			whole = whole.with(groupWhole)
		}
	}
	whole.clear = slices.DeleteFunc(whole.clear, func(row checkStateAnsweredRead) bool {
		return slices.Contains(whole.ask, row.checkStatePRRow) || slices.Contains(whole.keep, row.checkStatePRRow)
	})
	if err := read.persistFailures(ctx, head, answers); err != nil {
		return nil, expiry, ciWholeReads{}, err
	}
	return answers, expiry, whole, overflowed
}

// with is w and other together: every row either asks a whole read of its pull request or clears
// one, from the record of whichever repository the row's checks read. A row that any record asks
// a read for asks one: the request repairs a record that holds no whole run list, and the record
// repaired is the row's own where the row's key holds one (cireconcile ownRecordPartial), else the
// head's commit repository's.
func (w ciWholeReads) with(other ciWholeReads) ciWholeReads {
	for _, row := range other.ask {
		if !slices.Contains(w.ask, row) {
			w.ask = append(w.ask, row)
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

// checkStatesListenerRecordAt is the CI answer of each check of head from the listener's CI record
// of record, the repository whose record the checks read (checkStatesListenerCIAt), at head's pull
// requests.
func checkStatesListenerRecordAt(ctx context.Context, records delivery.CIRecords, head checkStateHead, record string) (map[string]checkStateCI, ciExpiry, ciWholeReads, error) {
	read := checkStatesReadOf(head)
	var expiry ciExpiry
	if len(read.proved) == 0 {
		return nil, expiry, ciWholeReads{}, nil
	}
	if !strings.EqualFold(record, head.repo) {
		read.subject = record + strings.TrimPrefix(read.subject, head.repo)
	}
	owner, name, named := strings.Cut(record, "/")
	if !named {
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: the repository names no owner", read.subject, head.sha)
	}
	if records == nil {
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: Dispatch runs with no CI bucket", read.subject, head.sha)
	}
	reads, failed := readCIRecords(ctx, records, owner, name, read.numbers, head.sha)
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
		return nil, expiry, ciWholeReads{}, fmt.Errorf("read the listener's CI record of %s at %s: %w", read.subject, head.sha, failed)
	case overflowed != nil:
		return read.unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", read.subject, head.sha)), expiry, ciWholeReads{}, overflowed
	}
	recorded := ciRecordedHeadOf(reads)
	names := read.names()
	selected, byID := ciSelectRecorded(recorded, head.ciMap, names, read.current, read.at)
	if len(held) == 0 {
		place := read.at
		place.Repo = record
		detail := ciRecordNote(place, read.numbers, false, recorded, nil)
		for _, name := range names {
			selected[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: detail}
		}
		bucket := headCIRecordsOf(reads, nil)
		answers, err := read.answers(ctx, head, record, false, &bucket, selected, byID, nil)
		return answers, expiry, ciWholeReads{}, err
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
			whole.clear = append(whole.clear, checkStateAnsweredRead{checkStatePRRow: row, asks: pr.wholeAsks})
		case !settled && needsRead && pr.wholeRead != head.sha:
			whole.ask = append(whole.ask, row)
		case !settled && needsRead:
			// The request this group needs already stands at the head: another group's record is
			// complete, and its clear would delete the request before the reconcile reads this one.
			whole.keep = append(whole.keep, row)
		}
	}
	bucket := headCIRecordsOf(reads, nil)
	var failures map[string]cichecks.FailedRuns
	if read.current && recorded.RunsWhole {
		input, _ := ciRecordedSelectionInput(recorded, head.ciMap, names, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	answers, err := read.answers(ctx, head, record, false, &bucket, selected, byID, failures)
	return answers, expiry, whole, err
}

// checkStatesCIAt is the CI answer of each check at head from Dispatch's CI record. A check reads
// the record checkStatesRecordRepos names. A parent's record needs check evidence for the commit.
// Each check's answer stays at the head's commit repository.
func checkStatesCIAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead) (map[string]checkStateCI, error) {
	read := checkStatesReadOf(head)
	if len(read.proved) == 0 {
		return nil, nil
	}
	known := map[string]bool{}
	hasFact := func(repo string) (bool, error) {
		if fact, held := known[refs.RepoKey(repo)]; held {
			return fact, nil
		}
		fact, err := parentCheckEvidence(ctx, evidence, repo, head.sha)
		if err != nil {
			return true, err
		}
		known[refs.RepoKey(repo)] = fact
		return fact, nil
	}
	repos, byRepo := checkStatesRecordRepos(head, read, hasFact)
	answers := make(map[string]checkStateCI, len(read.proved))
	for _, repo := range repos {
		at := head
		at.checks = byRepo[repo]
		if repo == "" {
			maps.Copy(answers, checkStatesReadOf(at).unread(ciScopedRecordMissing))
			continue
		}
		ciMap := head.ciMap
		if !strings.EqualFold(repo, head.repo) {
			ciMap = head.ciMaps[refs.RepoKey(repo)]
		}
		group, err := checkStatesCIRecordAt(ctx, evidence, dispatch, at, checkStatesReadOf(at), repo, ciMap)
		if err != nil {
			return nil, err
		}
		combineCIAnswers(answers, group)
	}
	return answers, read.persistFailures(ctx, head, answers)
}

func parentCheckEvidence(ctx context.Context, evidence cievents.Reader, repo, sha string) (bool, error) {
	recorded, err := evidence.Read(ctx, repo, sha)
	return recorded.Checks().Known, err
}

func checkStatesRecordRepos(head checkStateHead, read checkStatesRead, hasFact func(string) (bool, error)) (repos []string, byRepo map[string][]displaymodel.CheckBlock) {
	candidates, current := ciRecordCandidates(head)
	byRepo = map[string][]displaymodel.CheckBlock{}
	for _, p := range read.proved {
		applies := func(pr delivery.NewestHead) bool { return head.checkApplies(p.check.BlockID, pr.Repo, pr.Number) }
		records := selectCIRecords(read.at, ciRepoScope(p.check), candidates, applies, current, hasFact)
		records = checkStateRecordChoices(records, current)
		if len(records) == 0 {
			if _, held := byRepo[""]; !held {
				repos = append(repos, "")
			}
			byRepo[""] = append(byRepo[""], p.check)
			continue
		}
		for _, record := range records {
			if _, held := byRepo[record.Repo]; !held {
				repos = append(repos, record.Repo)
			}
			byRepo[record.Repo] = append(byRepo[record.Repo], p.check)
		}
	}
	return repos, byRepo
}

func checkStateRecordChoices(choices []ciRecordChoice, current func(delivery.NewestHead) bool) []ciRecordChoice {
	if len(choices) < 2 {
		return choices
	}
	firstFormer := slices.IndexFunc(choices, func(record ciRecordChoice) bool {
		return !current(record.rows[0])
	})
	if firstFormer > 0 {
		return choices[:firstFormer]
	}
	return choices
}

func (head checkStateHead) checkApplies(check, repo string, number int) bool {
	return head.pullChecks == nil || slices.ContainsFunc(head.pullChecks, func(pull workflowstore.PullCheckScope) bool {
		return pull.Number == number && strings.EqualFold(cmp.Or(pull.Repository, head.repo), repo) &&
			slices.Contains(pull.Checks, check)
	})
}

func ciRecordCandidates(head checkStateHead) (candidates []delivery.NewestHead, current func(delivery.NewestHead) bool) {
	open := map[delivery.NewestHead]bool{}
	for _, pr := range head.pullRequests {
		candidate := delivery.NewestHead{Repo: cmp.Or(pr.rowRepo, head.repo), HeadRepo: head.repo, Number: pr.number, HeadSHA: head.sha}
		if _, held := open[candidate]; !held {
			candidates = append(candidates, candidate)
		}
		open[candidate] = open[candidate] || !pr.isFormer
	}
	return candidates, func(candidate delivery.NewestHead) bool { return open[candidate] }
}

// checkStatesCIRecordAt is the CI answer of each check of read at head from the CI record of
// record, read with ciMap, that repository's CI map.
func checkStatesCIRecordAt(ctx context.Context, evidence cievents.Reader, dispatch cievents.DispatchChecks, head checkStateHead, read checkStatesRead, record string, ciMap cichecks.Map) (map[string]checkStateCI, error) {
	recorded, err := evidence.Read(ctx, record, head.sha)
	if err != nil {
		subject := read.subject
		if !strings.EqualFold(record, head.repo) {
			subject = record
		}
		return nil, fmt.Errorf("read the CI record of %s at %s: %w", subject, head.sha, err)
	}
	names := read.names()
	selected, byID := ciSelect(recorded, dispatch, ciMap, names, read.current, read.at)
	var failures map[string]cichecks.FailedRuns
	if read.current && slices.ContainsFunc(recorded.Runs, func(run cievidence.CheckRun) bool {
		return string(run.Status) == ciRunCompleted && run.Conclusion.Class() == cievidence.ClassFail
	}) {
		observed := recorded
		if slices.ContainsFunc(observed.Missing, incompleteCISuite) {
			observed.Missing = slices.DeleteFunc(slices.Clone(observed.Missing), incompleteCISuite)
		}
		input, _ := ciSelectionInput(observed, dispatch, ciMap, read.current, read.at)
		failures = cichecks.SelectFailures(input, names)
	}
	answers, err := read.answers(ctx, head, record, eventAbsenceVerified(recorded), nil, selected, byID, failures)
	if !recorded.Known {
		for key, answer := range answers {
			answer.missing = true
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

func ciSelectionInput(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, current bool, head delivery.NewestHead) (cichecks.Head, []string) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, head.CommitRepo(), ciHeadPlace(head)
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

func ciRecordReadsCounted(ctx context.Context) (context.Context, func() (listings, gets int64)) {
	counted, count := cistore.WithReadCount(ctx)
	return counted, func() (int64, int64) { return count.Listings(), count.Gets() }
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

// listenerCIFacts reports whether a candidate pull request uses the parent's installation.
// An unscoped check then uses the parent's listener record even when that record is missing.
// It reads each repository once and returns lookup errors so the check can report an unread record.
func listenerCIFacts(ctx context.Context, pool *store.Pool, candidates []delivery.NewestHead) func(repo string) (bool, error) {
	known := map[string]bool{}
	return func(repo string) (bool, error) {
		if fact, held := known[refs.RepoKey(repo)]; held {
			return fact, nil
		}
		var numbers []int
		for _, candidate := range candidates {
			if strings.EqualFold(candidate.Repo, repo) && !slices.Contains(numbers, candidate.Number) {
				numbers = append(numbers, candidate.Number)
			}
		}
		if pool == nil || len(numbers) == 0 {
			return false, nil
		}
		var fact bool
		if err := pool.QueryRow(ctx, `select exists (select from pull_request_heads
			where lower(repo) = lower($1) and number = any($2) and read_via is null)`, repo, numbers).Scan(&fact); err != nil {
			return true, fmt.Errorf("read whether the App is installed on %s's pull requests %v: %w", repo, numbers, err)
		}
		known[refs.RepoKey(repo)] = fact
		return fact, nil
	}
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
