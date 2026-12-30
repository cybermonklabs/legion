package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) resolveResultCommit(ctx context.Context, check resolvedCheck, checkRepo *string, sha string) (checkResolution, error) {
	resolution := check.checkResolution
	ci, err := isCIResultCheck(ctx, s.deps.Store.Pool, check)
	if err != nil {
		return resolution, err
	}
	if !ci {
		resolution.commitRepo, err = s.refuseUnknownCommit(ctx, s.deps.Store.Pool, check.IssueKey, checkRepo, sha)
		return resolution, err
	}
	event, err := s.deps.eventCIServing(ctx)
	if err != nil {
		return resolution, err
	}
	selected, err := s.resultCIRecords(ctx, check, sha, event)
	if err != nil {
		return resolution, err
	}
	if err := s.requireCIAbsence(ctx, check, selected.records, event); err != nil {
		return resolution, err
	}
	if err := refuseSupersededCIResult(ctx, s.deps.Store.Pool, check, selected.keys, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &selected.repo
	resolution.ciResultRepos = selected.keys
	resolution.ciAbsent = true
	return resolution, nil
}

type ciResultRecords struct {
	repo    string
	records []ciResultRecord
	keys    []string
}

type ciResultRecord struct {
	checkStateSubject
	siblings []ciListenerSibling
}

func (s *server) resultCIRecords(ctx context.Context, check resolvedCheck, sha string, event bool) (ciResultRecords, error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return ciResultRecords{}, err
	}
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, heads)
	if err != nil {
		return ciResultRecords{}, err
	}
	scope := ciRepoScopeOf(check.Attributes.CIRepo)
	var result ciResultRecords
	var commitRepos []string
	for _, subject := range subjects {
		if subject.head != sha || scope != "" && scope != subject.repo && ciScopedRowRepo(subject, scope) == "" {
			continue
		}
		commitRepos = append(commitRepos, subject.repo)
		if scope == "" && len(commitRepos) > 1 {
			return ciResultRecords{}, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; set ci_repo to identify one CI record", sha, commitRepos[0], commitRepos[1]))
		}
		candidates, current := ciRecordCandidates(checkStateHead{repo: subject.repo, sha: sha, pullRequests: subject.pullRequests})
		var hasFact func(string) (bool, error)
		if event {
			hasFact = func(repo string) (bool, error) {
				return parentCheckEvidence(ctx, s.deps.ciEvidence(), repo, sha)
			}
		} else {
			hasFact = listenerCIFacts(ctx, s.deps.Store.Pool, candidates)
		}
		for _, choice := range selectCIRecords(delivery.NewestHead{Repo: subject.repo, HeadSHA: sha}, scope, candidates, nil, current, hasFact) {
			index := slices.IndexFunc(result.records, func(record ciResultRecord) bool {
				return strings.EqualFold(record.repo, choice.Repo)
			})
			if index < 0 {
				index = len(result.records)
				result.records = append(result.records, ciResultRecord{checkStateSubject: checkStateSubject{repo: choice.Repo, head: sha}})
			}
			record := &result.records[index]
			record.siblings = append(record.siblings, choice.siblings...)
			for _, pr := range subject.pullRequests {
				if choice.hasPull(cmp.Or(pr.rowRepo, subject.repo), pr.number) && !slices.Contains(record.pullRequests, pr) {
					record.pullRequests = append(record.pullRequests, pr)
					record.current = record.current || !pr.isFormer
				}
			}
			for _, key := range ciAbsenceRepos(subject.repo, record.repo) {
				if !slices.Contains(result.keys, key) {
					result.keys = append(result.keys, key)
				}
			}
		}
	}
	switch {
	case len(commitRepos) == 0:
		return ciResultRecords{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	case len(result.records) == 0:
		return ciResultRecords{}, refused(ciScopedRecordMissing)
	case len(commitRepos) == 1:
		result.repo = commitRepos[0]
	case len(result.records) == 1:
		result.repo = result.records[0].repo
	default:
		return ciResultRecords{}, refused(fmt.Sprintf("ci_repo %s does not identify a unique CI record at commit %s", scope, sha))
	}
	return result, nil
}

// ciScopedRowRepo is the repository, as its row spells it, that a pull request at subject is keyed
// under where the check's ci_repo (scope) names it and it is not subject's commit repository: a
// parent's, whose CI record the check reads at subject (ciRecordHead). It is "" where scope names no
// repository, names subject's, or names none of its pull requests' keys.
func ciScopedRowRepo(subject checkStateSubject, scope string) string {
	if scope == "" || strings.EqualFold(scope, subject.repo) {
		return ""
	}
	for _, pr := range subject.pullRequests {
		if strings.EqualFold(pr.rowRepo, scope) {
			return pr.rowRepo
		}
	}
	return ""
}

// ciScopedBridgeHead is, at subject, a head the bridge keys under its commit repository
// (bridgeCIHeads), the head of the pull request at it keyed under scope, the check's ci_repo, where
// scope names another repository (a parent's): that pull request's row under scope, with subject's
// commit repository (a fork's) as its head's, at subject's commit. It holds where check has a
// CI-absent result under either repository. The named read can then verify the result in the
// parent's record, including a former head of the parent's pull request.
func ciScopedBridgeHead(check *displaymodel.CheckBlock, scope string, subject checkStateHead) (delivery.NewestHead, bool) {
	if scope == "" || strings.EqualFold(scope, subject.repo) {
		return delivery.NewestHead{}, false
	}
	for _, pr := range subject.pullRequests {
		if strings.EqualFold(pr.rowRepo, scope) &&
			(hasCIAbsenceAt(check, subject.repo, subject.sha) || hasCIAbsenceAt(check, pr.rowRepo, subject.sha)) {
			return delivery.NewestHead{Repo: pr.rowRepo, HeadRepo: subject.repo, Number: pr.number, HeadSHA: subject.sha}, true
		}
	}
	return delivery.NewestHead{}, false
}

// ciUnscopedBridgeHead finds a parent pull request for a check with no ci_repo when the
// check has a CI-absent result at that commit under the fork or the parent.
func ciUnscopedBridgeHead(check *displaymodel.CheckBlock, scope string, subject checkStateHead) (delivery.NewestHead, bool) {
	if scope != "" {
		return delivery.NewestHead{}, false
	}
	for _, pr := range subject.pullRequests {
		if pr.rowRepo != "" && !strings.EqualFold(pr.rowRepo, subject.repo) &&
			(hasCIAbsenceAt(check, subject.repo, subject.sha) || hasCIAbsenceAt(check, pr.rowRepo, subject.sha)) {
			return delivery.NewestHead{Repo: pr.rowRepo, HeadRepo: subject.repo, Number: pr.number, HeadSHA: subject.sha}, true
		}
	}
	return delivery.NewestHead{}, false
}

func (s *server) requireCIAbsence(ctx context.Context, check resolvedCheck, records []ciResultRecord, event bool) error {
	var missing error
	verified := false
	read := s.requireListenerCIAbsence
	if event {
		read = s.requireEventCIAbsence
	}
	for _, record := range records {
		absentRecord, err := read(ctx, check, record)
		switch {
		case err == nil:
			verified = true
		case !absentRecord:
			return err
		case missing == nil:
			missing = err
		}
	}
	if verified {
		return nil
	}
	return missing
}

func (s *server) requireEventCIAbsence(ctx context.Context, check resolvedCheck, tested ciResultRecord) (missing bool, err error) {
	name, sha := check.Attributes.CICheck, tested.head
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	recorded, err := s.deps.ciEvidence().Read(ctx, tested.repo, sha)
	if err != nil {
		return false, refused(ciRecordUnreadDetail(tested.repo, sha, err))
	}
	if !recorded.Known {
		return true, refused(eventAbsenceDetail(cichecks.Answer{}))
	}
	maps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, []string{refs.RepoKey(tested.repo)})
	if err != nil {
		return false, err
	}
	head := delivery.NewestHead{Repo: tested.repo, HeadSHA: sha, Number: tested.pullRequests[0].number}
	answers, _ := ciSelect(recorded, s.deps.DispatchChecks, maps[refs.RepoKey(tested.repo)], []string{name}, tested.current, head)
	selected := answers[name]
	ignored := cichecks.IsWholeSuiteJob(name)
	if !ignored && eventBridgeMarker(selected).id != 0 {
		return false, refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", sha, tested.repo))
	}
	if !eventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
		return false, refused(eventAbsenceDetail(selected))
	}
	return false, nil
}

func (s *server) requireListenerCIAbsence(ctx context.Context, check resolvedCheck, tested ciResultRecord) (missing bool, err error) {
	name := check.Attributes.CICheck
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	bucket := readHeadCIRecords(ctx, s.deps.CIRecords, checkStateHead{repo: tested.repo, sha: tested.head, pullRequests: tested.pullRequests})
	ignored := cichecks.IsWholeSuiteJob(name)
	if bucket.problem != "" && (ignored || len(tested.siblings) == 0) {
		return bucket.missing, refused(bucket.problem)
	}
	if ignored {
		return false, nil
	}
	maps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, []string{refs.RepoKey(tested.repo)})
	if err != nil {
		return false, err
	}
	head := delivery.NewestHead{Repo: tested.repo, HeadSHA: tested.head, Number: tested.pullRequests[0].number}
	failures, err := readListenerSiblingFailures(ctx, s.deps.CIRecords, head, tested.siblings, maps[refs.RepoKey(tested.repo)], []string{name})
	if _, failed := failures[name]; failed {
		return false, refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", tested.head, tested.repo))
	}
	if err != nil {
		return false, refused(ciRecordUnreadDetail(tested.repo, tested.head, err))
	}
	if bucket.problem != "" {
		return bucket.missing, refused(bucket.problem)
	}
	selected, _, problem := bucket.selection(maps[refs.RepoKey(tested.repo)], name, tested.current, head)
	if problem != "" {
		return false, refused(problem)
	}
	if !selected.AbsenceEligible {
		return false, refused(eventAbsenceDetail(selected))
	}
	return false, nil
}

func resultCheckWords(check resolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

func refuseSupersededCIResult(ctx context.Context, q queryer, check resolvedCheck, repos []string, sha string) error {
	if cichecks.IsWholeSuiteJob(check.Attributes.CICheck) {
		return nil
	}
	words := resultCheckWords(check)
	for _, key := range repos {
		state, err := readCISupersession(ctx, q, &words, key, sha)
		if err != nil {
			return err
		}
		if state != ciNeverSuperseded {
			return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "Dispatch already observed a counted CI run here")
		}
	}
	return nil
}

func preRollCIAbsenceRepo(commitRepo, record string) string {
	if record == "" || strings.EqualFold(record, commitRepo) {
		return ""
	}
	return record
}

func ciAbsenceRepos(commitRepo, record string) []string {
	repos := []string{strings.ToLower(commitRepo)}
	if repo := preRollCIAbsenceRepo(commitRepo, record); repo != "" {
		repos = append(repos, strings.ToLower(repo))
	}
	return repos
}

func hasOrdinaryResult(results []displaymodel.CheckResult) bool {
	for i := range results {
		if !results[i].CIAbsent {
			return true
		}
	}
	return false
}

func hasCIAbsenceAt(check *displaymodel.CheckBlock, repo, sha string, recordRepos ...string) bool {
	for i := range check.Results {
		result := &check.Results[i]
		if result.Retracted == nil && fallbackAt(result, repo, sha, recordRepos...) && sameFallbackWords(result) {
			return true
		}
	}
	return false
}

func sameFallbackWords(result *displaymodel.CheckResult) bool {
	return result.CheckWordsMoved != nil && !*result.CheckWordsMoved
}

func fallbackAt(result *displaymodel.CheckResult, repo, sha string, recordRepos ...string) bool {
	if !result.CIAbsent || result.CommitRepo == nil || result.CommitSHA != sha {
		return false
	}
	return strings.EqualFold(*result.CommitRepo, repo) || slices.ContainsFunc(recordRepos, func(record string) bool {
		return strings.EqualFold(*result.CommitRepo, record)
	})
}

const ciResultSuperseded = "the named CI job has authority at this repository and commit"

const wholeCIJobAbsentText = "Dispatch treats the whole-suite job named ci as absent for individual checks. "

func eventAbsenceVerified(recorded cievents.Head) bool {
	return recorded.Known && !recorded.StatusOnly && recorded.Whole() &&
		slices.ContainsFunc(recorded.Suites, func(suite cievents.Suite) bool {
			return suite.AppID == cichecks.GitHubActionsAppID && suite.Current && suite.Workflow != nil &&
				contracts.CountedWorkflowEvent(suite.Workflow.Event)
		})
}

func eventSelectionAbsent(answer cichecks.Answer) bool {
	return answer.Case == cichecks.CaseAbsent || answer.Case == "" && answer.Conclusion == "skipped"
}

func eventAbsenceDetail(answer cichecks.Answer) string {
	if !eventSelectionAbsent(answer) && answer.Detail != "" {
		return answer.Detail
	}
	return "Dispatch has no complete CI event record that proves the job is absent."
}

func eventBridgeMarker(answer cichecks.Answer) ciSupersedingRun {
	var id int64
	if answer.Case == "" && cievidence.Conclusion(answer.Conclusion).Ended() && !cievidence.Conclusion(answer.Conclusion).RanNothing() {
		for _, run := range answer.Runs {
			id = max(id, run.ID)
		}
	}
	if id == 0 {
		return ciSupersedingRun{}
	}
	switch delivery.ProofOfCheckRun(answer.Conclusion).Verdict {
	case model.CIStateFail:
		return ciSupersedingRun{id: id, outcome: ciSupersededFailure}
	case model.CIStatePass:
		return ciSupersedingRun{id: id, outcome: ciSupersededPass}
	default:
		return ciSupersedingRun{id: id, outcome: ciSupersededOther}
	}
}

func countedCIFailure(answer cichecks.Answer) ciSupersedingRun {
	marker := eventBridgeMarker(answer)
	if marker.outcome != ciSupersededFailure {
		return ciSupersedingRun{}
	}
	return marker
}

type listenerSiblingFailure struct {
	selected cichecks.Answer
	runs     map[int64]*ciRun
	marker   ciSupersedingRun
}

func (f listenerSiblingFailure) answer(check displaymodel.CheckBlock, name string, head delivery.NewestHead, words lineWords) checkStateCI {
	ci, result := ciAnswerOfSelection(check, name, head, f.selected, f.runs, words, ciCaseReadFailed)
	return checkStateCI{ci: ci, result: result, failure: f.marker}
}

func readListenerSiblingFailures(ctx context.Context, records delivery.CIRecords, at delivery.NewestHead,
	siblings []ciListenerSibling, ciMap cichecks.Map, names []string,
) (map[string]listenerSiblingFailure, error) {
	if records == nil || len(siblings) == 0 {
		return nil, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(at.CommitRepo())
	if err != nil {
		return nil, err
	}
	current := make(map[int]bool, len(siblings))
	var numbers []int
	for _, sibling := range siblings {
		if sibling.number == at.Number {
			continue
		}
		if _, held := current[sibling.number]; !held {
			numbers = append(numbers, sibling.number)
		}
		current[sibling.number] = current[sibling.number] || sibling.current
	}
	reads, err := readCIRecords(ctx, records, owner, repo, numbers, at.HeadSHA)
	failures := make(map[string]listenerSiblingFailure)
	for _, read := range reads {
		if !read.held {
			continue
		}
		head := at
		head.Number = read.number
		selected, runs := ciSelectRecorded(ciRecordedHeadOf([]ciRecordRead{read}), ciMap, names, current[read.number], head)
		for name, answer := range selected {
			if cichecks.IsWholeSuiteJob(name) {
				continue
			}
			marker := countedCIFailure(answer)
			if marker.id > failures[name].marker.id {
				failures[name] = listenerSiblingFailure{selected: answer, runs: runs, marker: marker}
			}
		}
	}
	return failures, err
}

// eventBridgeCIAnswer is the CI answer of check at at, a head whose commit repository names it, from
// selected, the selection of its job in record's CI record. A counted run supersedes, and a
// superseded result keeps unread, the CI-absent results stored under each key ciAbsenceRepos names.
func eventBridgeCIAnswer(ctx context.Context, pool *store.Pool, verified bool, selected cichecks.Answer, runs map[int64]*ciRun,
	check displaymodel.CheckBlock, name string, at delivery.NewestHead, record string, rememberCI bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
) (checkStateCI, error) {
	repos := ciAbsenceRepos(at.CommitRepo(), record)
	if cichecks.IsWholeSuiteJob(name) {
		if verified {
			return checkStateCI{fallbackRepos: repos}, nil
		}
		return bridgeUnreadCase(check, name, at, eventAbsenceDetail(selected), words, unreadCase), nil
	}
	if !eventSelectionAbsent(selected) {
		marker := eventBridgeMarker(selected)
		if rememberCI && marker.id != 0 && marker.outcome != ciSupersededFailure {
			for _, repo := range repos {
				if err := markCISupersession(ctx, pool, &check, repo, at.HeadSHA, marker); err != nil {
					return checkStateCI{}, err
				}
			}
		}
		answer, result := ciAnswerOfSelection(check, name, at, selected, runs, words, unreadCase)
		resolved := checkStateCI{ci: answer, result: result}
		if marker.outcome == ciSupersededFailure {
			resolved.failure = marker
		}
		return resolved, nil
	}
	if !verified || !selected.AbsenceEligible {
		return bridgeUnreadCase(check, name, at, eventAbsenceDetail(selected), words, unreadCase), nil
	}
	superseded := slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CISuperseded != 0 && fallbackAt(&result, at.CommitRepo(), at.HeadSHA, repos...) && sameFallbackWords(&result)
	})
	for _, repo := range repos {
		if superseded {
			break
		}
		var err error
		superseded, err = supersessions.superseded(ctx, pool, &check, repo, at.HeadSHA)
		if err != nil {
			return checkStateCI{}, err
		}
	}
	if superseded {
		return bridgeUnreadCase(check, name, at, "The named CI job superseded the agent's result, but its verdict is not available from the current selection.", words, unreadCase), nil
	}
	return checkStateCI{fallbackRepos: repos}, nil
}

func bridgeCIAnswer(ctx context.Context, pool *store.Pool, bucket headCIRecords, check displaymodel.CheckBlock,
	name string, at, record delivery.NewestHead, ciMap cichecks.Map, keepExpired, rememberCI bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
) (checkStateCI, error) {
	if bucket.readFailed {
		unreadCase = ciCaseReadFailed
	}
	if cichecks.IsWholeSuiteJob(name) {
		if bucket.problem != "" {
			answer := bridgeUnreadCase(check, name, at, bucket.problem, words, unreadCase)
			if !bucket.readFailed {
				answer.cannotDecide = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: bucket.problem}
			}
			return answer, nil
		}
		return checkStateCI{fallbackRepos: ciAbsenceRepos(at.CommitRepo(), record.CommitRepo())}, nil
	}
	selected, runs, problem := bucket.selection(ciMap, name, !keepExpired, record)
	if problem != "" && (eventSelectionAbsent(selected) || selected.Case == cichecks.CaseReadFailed ||
		selected.Case == "" && selected.Conclusion != "" && delivery.ProofOfCheckRun(selected.Conclusion).Verdict != model.CIStateFail) {
		answer := bridgeUnreadCase(check, name, at, problem, words, unreadCase)
		if !bucket.readFailed {
			answer.cannotDecide = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: problem, Missing: selected.Missing}
		}
		return answer, nil
	}
	answer, err := eventBridgeCIAnswer(ctx, pool, bucket.settled, selected, runs, check, name, at, record.CommitRepo(), rememberCI, supersessions, words, unreadCase)
	if selected.Case == cichecks.CaseAmbiguous && selected.AttemptsUnrecorded {
		answer.cannotDecide = selected
	}
	return answer, err
}

func (s *server) bridgeCIHeads(ctx context.Context, issue string, reader *comparisonReader) (map[ciHeadKey]checkStateHead, error) {
	attributed, err := reader.attributedHeads(ctx, issue)
	if err != nil {
		return nil, err
	}
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, attributed)
	if err != nil {
		return nil, err
	}
	heads := make(map[ciHeadKey]checkStateHead, len(subjects))
	for _, subject := range subjects {
		heads[ciHeadKeyOf(subject.repo, subject.head)] = checkStateHead{
			repo: subject.repo, sha: subject.head, pullRequests: subject.pullRequests, keepExpired: !subject.current,
		}
	}
	for _, head := range attributed {
		if head.Open {
			continue
		}
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		subject, held := heads[key]
		if !held {
			subject = checkStateHead{repo: head.CommitRepo(), sha: head.HeadSHA, keepExpired: true}
		}
		rowRepo := head.Repo
		if !slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
			return pr.number == head.Number && strings.EqualFold(pr.rowRepo, rowRepo)
		}) {
			subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: head.Number, isFormer: true, rowRepo: rowRepo})
		}
		heads[key] = subject
	}
	return heads, nil
}

// recordAt is h as record's CI record holds it, where record is the repository whose record a check
// reads at h (ciRecordHead): h itself where record is h's commit repository, and else the head of the
// pull requests at h keyed under record, a parent's, in the parent's record.
func (h checkStateHead) recordAt(record string) checkStateHead {
	if strings.EqualFold(record, h.repo) {
		return h
	}
	at := checkStateHead{repo: record, sha: h.sha, keepExpired: true}
	for _, pr := range h.pullRequests {
		if strings.EqualFold(pr.rowRepo, record) {
			at.pullRequests = append(at.pullRequests, pr)
			at.keepExpired = at.keepExpired && pr.isFormer
		}
	}
	return at
}

func (s *server) readBridgeCIAt(ctx context.Context, subject checkStateHead, at *ciAtHead,
	check displaymodel.CheckBlock, name string, head, record delivery.NewestHead, listed, verifyPulls bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
) (checkStateCI, error) {
	if verifyPulls {
		numbers := ciRecordNumbers(nil, subject)
		if at.bucket == nil || len(at.bridgePulls) != len(numbers) || slices.ContainsFunc(numbers, func(number int) bool {
			return !slices.Contains(at.bridgePulls, number)
		}) {
			bucket := readHeadCIRecords(ctx, s.deps.CIRecords, subject)
			at.bucket, at.bridgePulls = &bucket, numbers
		}
	} else if at.bucket == nil {
		bucket := readHeadCIRecords(ctx, s.deps.CIRecords, subject)
		at.bucket = &bucket
	}
	if listed && !cichecks.IsWholeSuiteJob(name) {
		selected := at.answers[name]
		if !eventSelectionAbsent(selected) || !selected.AbsenceEligible {
			return eventBridgeCIAnswer(ctx, s.deps.Store.Pool, false, selected, at.read.byID, check, name, head, record.CommitRepo(), false, supersessions, words, unreadCase)
		}
	}
	if len(at.bridgePulls) > 0 && !slices.Contains(at.bridgePulls, record.Number) {
		record.Number = at.bridgePulls[0]
	}
	return bridgeCIAnswer(ctx, s.deps.Store.Pool, *at.bucket, check, name, head, record, at.ciMap, subject.keepExpired, false, supersessions, words, unreadCase)
}

func annotateBridgeCI(results []displaymodel.CheckResult, atHead map[ciHeadKey]*model.CheckCI, fallbackRepos map[ciHeadKey][]string) {
	for i := range results {
		result := &results[i]
		if !result.CIAbsent || result.CommitRepo == nil {
			continue
		}
		counted := false
		for head, repos := range fallbackRepos {
			if fallbackAt(result, head.repo, head.commit, repos...) {
				counted = true
				break
			}
		}
		if counted {
			continue
		}
		answer, held := atHead[ciHeadKeyOf(*result.CommitRepo, result.CommitSHA)]
		switch {
		case !held:
			result.NotCounted = "this read has no verified evidence for the result's repository and commit"
		case answer != nil && answer.State == model.CIStateUnread:
			result.NotCounted = answer.Detail
		case answer != nil:
			result.NotCounted = ciResultSuperseded
		}
	}
}

type headCIRecords struct {
	reads      []ciRecordRead
	problem    string
	settled    bool
	missing    bool
	readFailed bool
}

func readHeadCIRecords(ctx context.Context, records delivery.CIRecords, head checkStateHead) headCIRecords {
	if records == nil {
		return headCIRecords{problem: "Dispatch runs with no CI bucket, so it holds no verified listener record."}
	}
	owner, repo, err := refs.SplitGitHubRepo(head.repo)
	if err != nil {
		return headCIRecords{problem: err.Error()}
	}
	if len(head.pullRequests) == 0 {
		return headCIRecords{problem: "Dispatch knows no pull request at this head."}
	}
	var numbers []int
	for _, pr := range head.pullRequests {
		if !slices.Contains(numbers, pr.number) {
			numbers = append(numbers, pr.number)
		}
	}
	reads, err := readCIRecords(ctx, records, owner, repo, numbers, head.sha)
	return headCIRecordsOf(reads, err)
}

func headCIRecordsOf(reads []ciRecordRead, err error) headCIRecords {
	if err != nil {
		return headCIRecords{problem: fmt.Sprintf("Dispatch could not read the listener's CI record: %v.", err), readFailed: true}
	}
	bucket := headCIRecords{reads: reads, settled: listenerAbsenceVerified(reads)}
	var held bool
	for _, read := range reads {
		switch {
		case read.overflow != nil:
			bucket.problem = "The listener's CI record overflowed, so it holds no whole run list."
			return bucket
		case read.held:
			held = true
		}
	}
	if !held {
		bucket.missing = len(reads) > 0
		bucket.problem = "The listener's CI bucket holds no record of this head."
	} else if !bucket.settled {
		bucket.problem = "Not every pull request's listener record has a verified settlement for this commit."
	}
	return bucket
}

func (b headCIRecords) gap(noBucket bool) string {
	gap := ciRecordGap(ciRecordedHeadOf(b.reads), noBucket, true)
	if gap != "" {
		return gap
	}
	for _, read := range b.reads {
		if gap := ciRecordGap(ciRecordedHeadOf([]ciRecordRead{read}), false, true); gap != "" {
			return gap
		}
	}
	if !b.settled {
		return "settlement not verified"
	}
	return ""
}

func (b headCIRecords) selection(ciMap cichecks.Map, name string, current bool, at delivery.NewestHead) (cichecks.Answer, map[int64]*ciRun, string) {
	selected, runs := ciSelectRecorded(ciRecordedHeadOf(b.reads), ciMap, []string{name}, current, at)
	answer := selected[name]
	problem := b.problem
	if answer.Case == cichecks.CaseReadFailed && problem == "" {
		problem = answer.Detail
	}
	return answer, runs, problem
}
