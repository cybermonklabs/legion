package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	tested, record, err := s.resultCISubject(ctx, check, sha, event)
	if err != nil {
		return resolution, err
	}
	if err := s.requireCIAbsence(ctx, check, record, event); err != nil {
		return resolution, err
	}
	if err := refuseSupersededCIResult(ctx, s.deps.Store.Pool, check, tested.repo, record.repo, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.repo
	resolution.ciRecordRepo = record.repo
	resolution.ciAbsent = true
	return resolution, nil
}

// resultCISubject is the subject a CI-absent result at sha names, tested: the head's commit
// repository, which names the head at every reader. record is the subject whose CI record the check
// reads there (ciRecordSubject), in which Dispatch verifies the job's absence: tested itself, or a
// parent's pull request's head in the parent's record, where the check's ci_repo names the parent,
// or names none and the parent's record holds check evidence. Before the switch, an installed
// parent's pull request is offered to the listener's record (listenerCIFacts).
func (s *server) resultCISubject(ctx context.Context, check resolvedCheck, sha string, event bool) (tested, record checkStateSubject, err error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return checkStateSubject{}, checkStateSubject{}, err
	}
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, heads)
	if err != nil {
		return checkStateSubject{}, checkStateSubject{}, err
	}
	var listenerPulls ciRecordPullRequests
	if !event {
		listenerPulls = make(ciRecordPullRequests)
		for _, subject := range subjects {
			if subject.head == sha {
				listenerPulls.add(subject.repo, subject.head, subject.pullRequests)
			}
		}
	}
	if check.Attributes.When == docs.CheckWhenBeforeMerge {
		var blocks []displaymodel.CheckBlock
		if check.approvedDocumentVersion != 0 {
			blocks, err = approvedCheckBlocks(ctx, s.deps.Store.Pool, check.ArtifactID, check.approvedDocumentVersion, "", nil)
		} else {
			blocks, err = liveCheckBlocks(ctx, s.deps.Store.Pool, s.deps.Docs, check.ArtifactID, nil)
		}
		if err != nil {
			return checkStateSubject{}, checkStateSubject{}, err
		}
		doc := checkapply.DocOf(checkapplyChecks(blocks))
		for index := range subjects {
			subject := &subjects[index]
			subject.pullRequests = slices.DeleteFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
				repo := pr.rowRepo
				if repo == "" {
					repo = subject.repo
				}
				return !slices.Contains(checkapply.ChecksForPR(doc, repo, subject.repo, pr.branch, pr.headRef), check.BlockID)
			})
			subject.current = slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
				return !pr.isFormer
			})
		}
		subjects = slices.DeleteFunc(subjects, func(subject checkStateSubject) bool {
			return len(subject.pullRequests) == 0
		})
	}
	scope := ciRepoScopeOf(check.Attributes.CIRepo)
	subject, err := ciTestedSubject(subjects, sha, refused, func(subject checkStateSubject) bool {
		return scope == "" || scope == subject.repo
	})
	if err == nil && subject == nil && scope != "" {
		subject, err = ciTestedSubject(subjects, sha, refused, func(subject checkStateSubject) bool {
			return ciScopedRowRepo(subject, scope) != ""
		})
	}
	if err != nil {
		return checkStateSubject{}, checkStateSubject{}, err
	}
	if subject == nil {
		return checkStateSubject{}, checkStateSubject{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	var hasFact func(string) (bool, error)
	var listenerNumber int
	if event {
		hasFact = func(repo string) (bool, error) {
			known, err := parentCheckEvidence(ctx, s.deps.ciEvidence(), repo, sha)
			return known || err != nil, err
		}
	} else {
		candidates, current, _ := ciRecordCandidates(checkStateHead{repo: subject.repo, sha: subject.head, pullRequests: subject.pullRequests})
		if selected, found := delivery.CIHeadFor(candidates, scope, func(delivery.NewestHead) bool { return true }, current); found {
			listenerNumber = selected.Number
		}
		hasFact = listenerCIFacts(ctx, s.deps.Store.Pool, candidates)
	}
	record = ciRecordSubject(*subject, scope, hasFact)
	if record.repo == "" {
		return checkStateSubject{}, checkStateSubject{}, refused(ciScopedRecordMissing)
	}
	if !event {
		at := delivery.NewestHead{Repo: record.repo, HeadSHA: sha, Number: listenerNumber}
		var aliases []checkStatePullRequest
		if strings.EqualFold(at.Repo, subject.repo) {
			aliases = subject.pullRequests
		}
		record.pullRequests = listenerPulls.at(at, aliases)
		record.current = slices.ContainsFunc(record.pullRequests, func(pr checkStatePullRequest) bool { return !pr.isFormer })
	}
	return *subject, record, nil
}

// ciTestedSubject is the subject at sha that names says a CI-absent result names, or nil; two such
// subjects in different repositories are refused.
func ciTestedSubject(subjects []checkStateSubject, sha string, refused func(string) error, names func(checkStateSubject) bool) (*checkStateSubject, error) {
	var tested *checkStateSubject
	for i := range subjects {
		subject := &subjects[i]
		if subject.head != sha || !names(*subject) {
			continue
		}
		if tested != nil && tested.repo != subject.repo {
			return nil, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; scope the check with ci_repo", sha, tested.repo, subject.repo))
		}
		tested = subject
	}
	return tested, nil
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
// CI-absent result at subject under either repository: written now under the fork, or stored before
// the roll under the parent (preRollCIAbsenceRepo). The results route's read naming the commit
// admits it there as main did, which keyed such a head, a former head of the parent's pull request
// in its row's open lifetime (checkStateSubjects), under the parent; the read then verifies the
// result in the parent's record (ciRecordHead). false where scope names no repository or subject's
// own, or no pull request at subject is keyed under scope.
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

// ciRecordSubject is subject as the CI record its check reads under scope holds it (ciRecordHead,
// whose hasFact says whether a parent's record holds a fact of the commit): subject itself, or the
// head of the pull requests at subject keyed under a parent, in the parent's record.
func ciRecordSubject(subject checkStateSubject, scope string, hasFact func(string) (bool, error)) checkStateSubject {
	candidates, current, parent := ciRecordCandidates(checkStateHead{repo: subject.repo, sha: subject.head, pullRequests: subject.pullRequests})
	if !parent {
		return subject
	}
	repo := ciRecordHead(delivery.NewestHead{Repo: subject.repo, HeadSHA: subject.head}, scope, candidates, nil, current, hasFact).Repo
	if strings.EqualFold(repo, subject.repo) {
		return subject
	}
	record := checkStateSubject{repo: repo, head: subject.head}
	for _, pr := range subject.pullRequests {
		if strings.EqualFold(pr.rowRepo, repo) {
			record.pullRequests = append(record.pullRequests, pr)
			record.current = record.current || !pr.isFormer
		}
	}
	return record
}

func (s *server) requireCIAbsence(ctx context.Context, check resolvedCheck, tested checkStateSubject, event bool) error {
	if event {
		return s.requireEventCIAbsence(ctx, check, tested)
	}
	return s.requireListenerCIAbsence(ctx, check, tested)
}

func (s *server) requireEventCIAbsence(ctx context.Context, check resolvedCheck, tested checkStateSubject) error {
	name, sha := check.Attributes.CICheck, tested.head
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	recorded, err := s.deps.ciEvidence().Read(ctx, tested.repo, sha)
	if err != nil {
		return refused(ciRecordUnreadDetail(tested.repo, sha, err))
	}
	maps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, []string{refs.RepoKey(tested.repo)})
	if err != nil {
		return err
	}
	head := delivery.NewestHead{Repo: tested.repo, HeadSHA: sha, Number: tested.pullRequests[0].number}
	answers, _ := ciSelect(recorded, s.deps.DispatchChecks, maps[refs.RepoKey(tested.repo)], []string{name}, tested.current, head)
	selected := answers[name]
	ignored := cichecks.IsWholeSuiteJob(name)
	if !ignored && eventBridgeMarker(selected).id != 0 {
		return refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", sha, tested.repo))
	}
	if !eventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
		return refused(eventAbsenceDetail(selected))
	}
	return nil
}

func (s *server) requireListenerCIAbsence(ctx context.Context, check resolvedCheck, tested checkStateSubject) error {
	name := check.Attributes.CICheck
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	bucket := readHeadCIRecords(ctx, s.deps.CIRecords, checkStateHead{repo: tested.repo, sha: tested.head, pullRequests: tested.pullRequests})
	if bucket.problem != "" {
		return refused(bucket.problem)
	}
	if cichecks.IsWholeSuiteJob(name) {
		return nil
	}
	maps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, []string{refs.RepoKey(tested.repo)})
	if err != nil {
		return err
	}
	head := delivery.NewestHead{Repo: tested.repo, HeadSHA: tested.head, Number: tested.pullRequests[0].number}
	selected, _, problem := bucket.selection(maps[refs.RepoKey(tested.repo)], name, tested.current, head)
	if problem != "" {
		return refused(problem)
	}
	if !selected.AbsenceEligible {
		return refused(eventAbsenceDetail(selected))
	}
	return nil
}

func resultCheckWords(check resolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

// refuseSupersededCIResult refuses a CI-absent result of check at sha, in a head whose commit
// repository is repo and whose CI record the check reads is record's, where a counted CI run already
// superseded one there, under any key such a result is stored under (ciAbsenceRepos).
func refuseSupersededCIResult(ctx context.Context, q queryer, check resolvedCheck, repo, record, sha string) error {
	if cichecks.IsWholeSuiteJob(check.Attributes.CICheck) {
		return nil
	}
	words := resultCheckWords(check)
	for _, key := range ciAbsenceRepos(repo, record) {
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

// preRollCIAbsenceRepo is the repository main stored a CI-absent result under at a head whose commit
// repository is commitRepo, where that differs from commitRepo: record, the repository whose CI
// record the check reads there (ciRecordHead), a parent's. Main named the head of a parent's pull
// request by the parent and read the parent's record there. It is "" where the check reads
// commitRepo's record, in which main never verified such a result.
func preRollCIAbsenceRepo(commitRepo, record string) string {
	if record == "" || strings.EqualFold(record, commitRepo) {
		return ""
	}
	return record
}

// ciAbsenceRepos is each key, lowercased, a CI-absent result at a head whose commit repository is
// commitRepo, and whose CI record the check reads is record's, is stored under: commitRepo, and the
// parent's where main stored it there (preRollCIAbsenceRepo). A counted run supersedes such a result
// under each key, and a superseded one under any key refuses a new one.
func ciAbsenceRepos(commitRepo, record string) []string {
	repos := []string{strings.ToLower(commitRepo)}
	if repo := preRollCIAbsenceRepo(commitRepo, record); repo != "" {
		repos = append(repos, strings.ToLower(repo))
	}
	return repos
}

// carryCIAbsence names by commitRepo, the head's commit repository, each CI-absent result of check at
// sha that main stored under repo (preRollCIAbsenceRepo), so it reads, stands and is superseded at
// the head as one written now does. An empty repo carries nothing.
func carryCIAbsence(check *displaymodel.CheckBlock, repo, commitRepo, sha string) {
	if repo == "" {
		return
	}
	for i := range check.Results {
		result := &check.Results[i]
		if fallbackAt(result, repo, sha) {
			named := strings.ToLower(commitRepo)
			result.CommitRepo = &named
		}
	}
}

func hasOrdinaryResult(results []displaymodel.CheckResult) bool {
	for i := range results {
		if !results[i].CIAbsent {
			return true
		}
	}
	return false
}

func hasCIAbsenceAt(check *displaymodel.CheckBlock, repo, sha string) bool {
	for i := range check.Results {
		result := &check.Results[i]
		if result.Retracted == nil && fallbackAt(result, repo, sha) && sameFallbackWords(result) {
			return true
		}
	}
	return false
}

func sameFallbackWords(result *displaymodel.CheckResult) bool {
	return result.CheckWordsMoved != nil && !*result.CheckWordsMoved
}

func fallbackAt(result *displaymodel.CheckResult, repo, sha string) bool {
	return result.CIAbsent && result.CommitRepo != nil && result.CommitSHA == sha && strings.EqualFold(*result.CommitRepo, repo)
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

// eventBridgeCIAnswer is the CI answer of check at at, a head whose commit repository names it, from
// selected, the selection of its job in record's CI record. A counted run supersedes, and a
// superseded result keeps unread, the CI-absent results stored under each key ciAbsenceRepos names.
func eventBridgeCIAnswer(ctx context.Context, pool *store.Pool, verified bool, selected cichecks.Answer, runs map[int64]*ciRun,
	check displaymodel.CheckBlock, name string, at delivery.NewestHead, record string, rememberCI bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
) (checkStateCI, error) {
	if cichecks.IsWholeSuiteJob(name) {
		if verified {
			return checkStateCI{}, nil
		}
		return bridgeUnreadCase(check, name, at, eventAbsenceDetail(selected), words, unreadCase), nil
	}
	repos := ciAbsenceRepos(at.CommitRepo(), record)
	if !eventSelectionAbsent(selected) {
		if marker := eventBridgeMarker(selected); rememberCI && marker.id != 0 {
			for _, repo := range repos {
				if err := markCISupersession(ctx, pool, &check, repo, at.HeadSHA, marker); err != nil {
					return checkStateCI{}, err
				}
			}
		}
		answer, result := ciAnswerOfSelection(check, name, at, selected, runs, words, unreadCase)
		return checkStateCI{ci: answer, result: result}, nil
	}
	if !verified || !selected.AbsenceEligible {
		return bridgeUnreadCase(check, name, at, eventAbsenceDetail(selected), words, unreadCase), nil
	}
	superseded := slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CISuperseded != 0 && fallbackAt(&result, at.CommitRepo(), at.HeadSHA) && sameFallbackWords(&result)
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
	return checkStateCI{}, nil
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
		return checkStateCI{}, nil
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

// readBridgeCIAt is the CI answer of check at head, whose CI-absent result Dispatch verifies against
// subject, the head as the record the check reads holds it (checkStateHead.recordAt).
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

func annotateBridgeCI(results []displaymodel.CheckResult, atHead map[ciHeadKey]*model.CheckCI) {
	for i := range results {
		result := &results[i]
		if !result.CIAbsent || result.CommitRepo == nil {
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
