package api

import (
	"context"
	"fmt"
	"reflect"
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
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return resolution, err
	}
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, heads)
	if err != nil {
		return resolution, err
	}
	scope := ciRepoScopeOf(check.Attributes.CIRepo)
	var tested *checkStateSubject
	for i := range subjects {
		subject := &subjects[i]
		if subject.head != sha || (scope != "" && scope != subject.repo) {
			continue
		}
		if tested != nil && tested.repo != subject.repo {
			return resolution, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; scope the check with ci_repo", sha, tested.repo, subject.repo))
		}
		tested = subject
	}
	if tested == nil {
		return resolution, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	facts := &standingFacts{server: s}
	if scope == "" {
		elsewhere, err := facts.hiddenHeadElsewhere(ctx, check.IssueKey, *tested)
		if err != nil {
			return resolution, err
		}
		if elsewhere {
			return resolution, refused(fmt.Sprintf("commit %s belongs to pull requests in more than one repository; scope the check with ci_repo", sha))
		}
	}
	if err := s.requireCIAbsence(ctx, facts, check, *tested); err != nil {
		return resolution, err
	}
	if err := refuseSupersededCIResult(ctx, s.deps.Store.Pool, check, tested.repo, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.repo
	resolution.ciAbsent = true
	return resolution, nil
}

// requireCIAbsence judges by the CI record and the checks map that the results read judges by. By the caller's own rows
// a job whose run or map they may not read would count as absent.
func (s *server) requireCIAbsence(ctx context.Context, facts *standingFacts, check resolvedCheck, tested checkStateSubject) error {
	name, sha, repo := check.Attributes.CICheck, tested.head, refs.RepoKey(tested.repo)
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	event, err := s.deps.eventCIServing(ctx)
	if err != nil {
		return err
	}
	head := delivery.NewestHead{Repo: tested.repo, HeadSHA: sha, Number: tested.pullRequests[0].number}
	if event {
		recorded, hidden, err := facts.ciRecord(ctx, tested.repo, sha)
		if err != nil {
			return refused(ciRecordUnreadDetail(tested.repo, sha, err))
		}
		judged, own, err := facts.ciMaps(ctx, s.deps.Store.Pool, []string{repo})
		if err != nil {
			return err
		}
		selected := judgedSelection(judged[repo], own[repo], func(ciMap cichecks.Map) cichecks.Answer {
			answers, _ := ciSelect(recorded, s.deps.DispatchChecks, ciMap, []string{name}, tested.current, head)
			return answers[name]
		})
		if hidden {
			selected.Detail = ""
		}
		ignored := cichecks.IsWholeSuiteJob(name)
		if !ignored && eventBridgeMarker(selected).id != 0 {
			return refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", sha, tested.repo))
		}
		if !eventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
			return refused(eventAbsenceDetail(selected))
		}
		return nil
	}
	bucket := readHeadCIRecords(ctx, s.deps.CIRecords, checkStateHead{repo: tested.repo, sha: sha, pullRequests: tested.pullRequests})
	if bucket.problem != "" {
		return refused(bucket.problem)
	}
	if cichecks.IsWholeSuiteJob(name) {
		return nil
	}
	judged, own, err := facts.ciMaps(ctx, s.deps.Store.Pool, []string{repo})
	if err != nil {
		return err
	}
	selected := judgedSelection(judged[repo], own[repo], func(ciMap cichecks.Map) cichecks.Answer {
		answer, _, _ := bucket.selection(ciMap, name, tested.current, head)
		return answer
	})
	if !selected.AbsenceEligible {
		return refused(eventAbsenceDetail(selected))
	}
	return nil
}

// judgedSelection is choose's answer by the judged checks map. Where the caller's own map gives another answer, the
// detail names jobs of a map that they may not read, so it is left out.
func judgedSelection(judged, own cichecks.Map, choose func(cichecks.Map) cichecks.Answer) cichecks.Answer {
	selected := choose(judged)
	if !reflect.DeepEqual(judged, own) && !reflect.DeepEqual(choose(own), selected) {
		selected.Detail = ""
	}
	return selected
}

func resultCheckWords(check resolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

func refuseSupersededCIResult(ctx context.Context, q queryer, check resolvedCheck, repo, sha string) error {
	if cichecks.IsWholeSuiteJob(check.Attributes.CICheck) {
		return nil
	}
	words := resultCheckWords(check)
	state, err := readCISupersession(ctx, q, &words, repo, sha)
	if err != nil {
		return err
	}
	if state != ciNeverSuperseded {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "Dispatch already observed a counted CI run here")
	}
	return nil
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

func eventBridgeCIAnswer(ctx context.Context, pool *store.Pool, verified bool, selected cichecks.Answer, runs map[int64]*ciRun,
	check displaymodel.CheckBlock, name string, at delivery.NewestHead, rememberCI bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
) (checkStateCI, error) {
	if cichecks.IsWholeSuiteJob(name) {
		if verified {
			return checkStateCI{}, nil
		}
		return bridgeUnreadCase(check, name, at, eventAbsenceDetail(selected), words, unreadCase), nil
	}
	if !eventSelectionAbsent(selected) {
		if marker := eventBridgeMarker(selected); rememberCI && marker.id != 0 {
			if err := markCISupersession(ctx, pool, &check, strings.ToLower(at.Repo), at.HeadSHA, marker); err != nil {
				return checkStateCI{}, err
			}
		}
		answer, result := ciAnswerOfSelection(check, name, at, selected, runs, words, unreadCase)
		return checkStateCI{ci: answer, result: result}, nil
	}
	if !verified || !selected.AbsenceEligible {
		return bridgeUnreadCase(check, name, at, eventAbsenceDetail(selected), words, unreadCase), nil
	}
	superseded := slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CISuperseded != 0 && fallbackAt(&result, at.Repo, at.HeadSHA) && sameFallbackWords(&result)
	})
	if !superseded {
		var err error
		superseded, err = supersessions.superseded(ctx, pool, &check, at.Repo, at.HeadSHA)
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
	name string, at delivery.NewestHead, ciMap cichecks.Map, keepExpired, rememberCI bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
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
	selected, runs, problem := bucket.selection(ciMap, name, !keepExpired, at)
	if problem != "" && (eventSelectionAbsent(selected) || selected.Case == cichecks.CaseReadFailed ||
		selected.Case == "" && selected.Conclusion != "" && delivery.ProofOfCheckRun(selected.Conclusion).Verdict != model.CIStateFail) {
		answer := bridgeUnreadCase(check, name, at, problem, words, unreadCase)
		if !bucket.readFailed {
			answer.cannotDecide = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: problem, Missing: selected.Missing}
		}
		return answer, nil
	}
	answer, err := eventBridgeCIAnswer(ctx, pool, bucket.settled, selected, runs, check, name, at, rememberCI, supersessions, words, unreadCase)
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
	var subjects []checkStateSubject
	if reader.captureItemIdentities {
		captured, found := reader.itemSubjects[issue]
		if !found {
			return nil, fmt.Errorf("result CI subjects have no captured item decisions")
		}
		subjects = captured.subjects
	} else {
		subjects, err = reader.facts.subjects(ctx, s.deps.Store.Pool, attributed)
		if err != nil {
			return nil, err
		}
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
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		subject, held := heads[key]
		if !held {
			subject = checkStateHead{repo: head.Repo, sha: head.HeadSHA, keepExpired: true}
		}
		rowRepo := head.RowRepo()
		if !slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
			return pr.number == head.Number && strings.EqualFold(pr.rowRepo, rowRepo)
		}) {
			subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: head.Number, isFormer: true, rowRepo: rowRepo})
		}
		if reader.captureItemIdentities {
			captured := reader.itemSubjects[issue]
			captured.hidden[key] = captured.hidden[key] || reader.itemHeads[head]
		}
		heads[key] = subject
	}
	return heads, nil
}

func (s *server) readBridgeCIAt(ctx context.Context, reader *comparisonReader, cache map[ciHeadKey]headCIRecords, subject checkStateHead, at ciAtHead,
	check displaymodel.CheckBlock, name string, head delivery.NewestHead, listed bool, supersessions *ciSupersessionReads, words lineWords, unreadCase string,
) (checkStateCI, error) {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	bucket, held := cache[key]
	if !held {
		if at.bucket != nil {
			bucket = *at.bucket
		} else {
			bucket = readHeadCIRecords(ctx, s.deps.CIRecords, subject)
		}
		cache[key] = bucket
	}
	if listed && !cichecks.IsWholeSuiteJob(name) {
		selected := at.answers[name]
		if !eventSelectionAbsent(selected) || !selected.AbsenceEligible {
			return eventBridgeCIAnswer(ctx, s.deps.Store.Pool, false, selected, at.read.byID, check, name, head, false, supersessions, words, unreadCase)
		}
	}
	if !reflect.DeepEqual(at.ciMap, at.ownMap) {
		judged, _, _ := bucket.selection(at.ciMap, name, !subject.keepExpired, head)
		own, _, _ := bucket.selection(at.ownMap, name, !subject.keepExpired, head)
		if !reflect.DeepEqual(own, judged) {
			reader.hideCI(head)
		}
	}
	return bridgeCIAnswer(ctx, s.deps.Store.Pool, bucket, check, name, head, at.ciMap, subject.keepExpired, false, supersessions, words, unreadCase)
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
