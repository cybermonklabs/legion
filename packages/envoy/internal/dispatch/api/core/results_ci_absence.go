package core

import (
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

// ciScopedBridgeHead is, at subject, a head the bridge keys under its commit repository
// (bridgeCIHeads), the head of the pull request at it keyed under scope, the check's ci_repo, where
// scope names another repository (a parent's): that pull request's row under scope, with subject's
// commit repository (a fork's) as its head's, at subject's commit. It holds where check has a
// CI-absent result under either repository. The named read can then verify the result in the
// parent's record, including a former head of the parent's pull request.
func ciScopedBridgeHead(check *displaymodel.CheckBlock, scope string, subject CheckStateHead) (delivery.NewestHead, bool) {
	if scope == "" || strings.EqualFold(scope, subject.Repo) {
		return delivery.NewestHead{}, false
	}
	for _, pr := range subject.PullRequests {
		if strings.EqualFold(pr.RowRepo, scope) &&
			(HasCIAbsenceAt(check, subject.Repo, subject.Sha) || HasCIAbsenceAt(check, pr.RowRepo, subject.Sha)) {
			return delivery.NewestHead{Repo: pr.RowRepo, HeadRepo: subject.Repo, Number: pr.Number, HeadSHA: subject.Sha}, true
		}
	}
	return delivery.NewestHead{}, false
}

// ciUnscopedBridgeHead finds a parent pull request for a check with no ci_repo when the
// check has a CI-absent result at that commit under the fork or the parent.
func ciUnscopedBridgeHead(check *displaymodel.CheckBlock, scope string, subject CheckStateHead) (delivery.NewestHead, bool) {
	if scope != "" {
		return delivery.NewestHead{}, false
	}
	for _, pr := range subject.PullRequests {
		if pr.RowRepo != "" && !strings.EqualFold(pr.RowRepo, subject.Repo) &&
			(HasCIAbsenceAt(check, subject.Repo, subject.Sha) || HasCIAbsenceAt(check, pr.RowRepo, subject.Sha)) {
			return delivery.NewestHead{Repo: pr.RowRepo, HeadRepo: subject.Repo, Number: pr.Number, HeadSHA: subject.Sha}, true
		}
	}
	return delivery.NewestHead{}, false
}

func preRollCIAbsenceRepo(commitRepo, record string) string {
	if record == "" || strings.EqualFold(record, commitRepo) {
		return ""
	}
	return record
}

// CiAbsenceRepos gives the stored result and supersession keys for this record at a head.
func CiAbsenceRepos(commitRepo, record string) []string {
	repos := []string{strings.ToLower(commitRepo)}
	if repo := preRollCIAbsenceRepo(commitRepo, record); repo != "" {
		repos = append(repos, strings.ToLower(repo))
	}
	return repos
}

// CiScopedRowRepo is the repository, as its row spells it, that a pull request at subject is keyed
// under where the check's ci_repo (scope) names it and it is not subject's commit repository: a
// parent's, whose CI record the check reads at subject. It is "" where scope names no
// repository, names subject's, or names none of its pull requests' keys.
func CiScopedRowRepo(subject CheckStateSubject, scope string) string {
	if scope == "" || strings.EqualFold(scope, subject.Repo) {
		return ""
	}
	for _, pr := range subject.PullRequests {
		if strings.EqualFold(pr.RowRepo, scope) {
			return pr.RowRepo
		}
	}
	return ""
}

func (d Deps) StoredCIEvidence() bool {
	switch d.CIEvidence.(type) {
	case nil, cievents.StoreReader, *cievents.StoreReader:
		return true
	}
	return false
}

func HasOrdinaryResult(results []displaymodel.CheckResult) bool {
	for i := range results {
		if !results[i].CIAbsent {
			return true
		}
	}
	return false
}

func HasCIAbsenceAt(check *displaymodel.CheckBlock, repo, sha string, recordRepos ...string) bool {
	for i := range check.Results {
		result := &check.Results[i]
		if result.Retracted == nil && FallbackAt(result, repo, sha, recordRepos...) && sameFallbackWords(result) {
			return true
		}
	}
	return false
}

func sameFallbackWords(result *displaymodel.CheckResult) bool {
	return result.CheckWordsMoved != nil && !*result.CheckWordsMoved
}

func FallbackAt(result *displaymodel.CheckResult, repo, sha string, recordRepos ...string) bool {
	if !result.CIAbsent || result.CommitRepo == nil || result.CommitSHA != sha {
		return false
	}
	return strings.EqualFold(*result.CommitRepo, repo) || slices.ContainsFunc(recordRepos, func(record string) bool {
		return strings.EqualFold(*result.CommitRepo, record)
	})
}

const ciResultSuperseded = "the named CI job has authority at this repository and commit"

const WholeCIJobAbsentText = "Dispatch treats the whole-suite job named ci as absent for individual checks. "

func EventAbsenceVerified(recorded cievents.Head) bool {
	return recorded.Known && !recorded.StatusOnly && recorded.Whole() &&
		slices.ContainsFunc(recorded.Suites, func(suite cievents.Suite) bool {
			return suite.AppID == cichecks.GitHubActionsAppID && suite.Current && suite.Workflow != nil &&
				contracts.CountedWorkflowEvent(suite.Workflow.Event)
		})
}

func eventSelectionAbsent(answer cichecks.Answer) bool {
	return answer.Case == cichecks.CaseAbsent || answer.Case == "" && answer.Conclusion == "skipped"
}

func EventAbsenceDetail(answer cichecks.Answer) string {
	if !eventSelectionAbsent(answer) && answer.Detail != "" {
		return answer.Detail
	}
	return "Dispatch has no complete CI event record that proves the job is absent."
}

func EventBridgeMarker(answer cichecks.Answer) ciSupersedingRun {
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
		return ciSupersedingRun{Id: id, outcome: ciSupersededFailure}
	case model.CIStatePass:
		return ciSupersedingRun{Id: id, outcome: ciSupersededPass}
	default:
		return ciSupersedingRun{Id: id, outcome: ciSupersededOther}
	}
}

func CountedCIFailure(answer cichecks.Answer) ciSupersedingRun {
	marker := EventBridgeMarker(answer)
	if marker.outcome != ciSupersededFailure {
		return ciSupersedingRun{}
	}
	return marker
}

type listenerSiblingFailure struct {
	selected cichecks.Answer
	runs     map[int64]*CiRun
	marker   ciSupersedingRun
}

func (f listenerSiblingFailure) Answer(check displaymodel.CheckBlock, name string, head delivery.NewestHead, words LineWords) CheckStateCI {
	ci, result := CiAnswerOfSelection(check, name, head, f.selected, f.runs, words, CiCaseReadFailed)
	return CheckStateCI{Ci: ci, Result: result, Failure: f.marker}
}

// ReadListenerSiblingFailures reads each additional alias separately so only a counted failure
// contributes to the check's answer.
func ReadListenerSiblingFailures(ctx context.Context, records delivery.CIRecords, at delivery.NewestHead,
	siblings []CiListenerSibling, ciMap cichecks.Map, names []string,
) (map[string]listenerSiblingFailure, []CiRecordRead, error) {
	if records == nil || len(siblings) == 0 {
		return nil, nil, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(at.CommitRepo())
	if err != nil {
		return nil, nil, err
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
	reads, err := ReadCIRecords(ctx, records, owner, repo, numbers, at.HeadSHA)
	failures := make(map[string]listenerSiblingFailure)
	for _, read := range reads {
		if !read.Held {
			continue
		}
		head := at
		head.Number = read.Number
		selected, runs := CiSelectRecorded(CiRecordedHeadOf([]CiRecordRead{read}), ciMap, names, current[read.Number], head)
		for name, answer := range selected {
			if cichecks.IsWholeSuiteJob(name) {
				continue
			}
			marker := CountedCIFailure(answer)
			if marker.Id > failures[name].marker.Id {
				failures[name] = listenerSiblingFailure{selected: answer, runs: runs, marker: marker}
			}
		}
	}
	return failures, reads, err
}

// EventBridgeCIAnswer is the CI answer of check at at, a head whose commit repository names it, from
// selected, the selection of its job in record's CI record. A counted run supersedes, and a
// superseded result keeps unread, the CI-absent results stored under each key CiAbsenceRepos names.
func EventBridgeCIAnswer(ctx context.Context, pool *store.Pool, verified bool, selected cichecks.Answer, runs map[int64]*CiRun,
	check displaymodel.CheckBlock, name string, at delivery.NewestHead, record string, rememberCI bool, supersessions *ciSupersessionReads, words LineWords, unreadCase string,
) (CheckStateCI, error) {
	repos := CiAbsenceRepos(at.CommitRepo(), record)
	if cichecks.IsWholeSuiteJob(name) {
		if verified {
			return CheckStateCI{FallbackRepos: repos}, nil
		}
		return bridgeUnreadCase(check, name, at, EventAbsenceDetail(selected), words, unreadCase), nil
	}
	if !eventSelectionAbsent(selected) {
		marker := EventBridgeMarker(selected)
		if rememberCI && marker.Id != 0 && marker.outcome != ciSupersededFailure {
			for _, repo := range repos {
				if err := markCISupersession(ctx, pool, &check, repo, at.HeadSHA, marker); err != nil {
					return CheckStateCI{}, err
				}
			}
		}
		answer, result := CiAnswerOfSelection(check, name, at, selected, runs, words, unreadCase)
		resolved := CheckStateCI{Ci: answer, Result: result}
		if marker.outcome == ciSupersededFailure {
			resolved.Failure = marker
		}
		return resolved, nil
	}
	if !verified || !selected.AbsenceEligible {
		return bridgeUnreadCase(check, name, at, EventAbsenceDetail(selected), words, unreadCase), nil
	}
	superseded := slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CISuperseded != 0 && FallbackAt(&result, at.CommitRepo(), at.HeadSHA, repos...) && sameFallbackWords(&result)
	})
	for _, repo := range repos {
		if superseded {
			break
		}
		var err error
		superseded, err = supersessions.superseded(ctx, pool, &check, repo, at.HeadSHA)
		if err != nil {
			return CheckStateCI{}, err
		}
	}
	if superseded {
		return bridgeUnreadCase(check, name, at, "The named CI job superseded the agent's result, but its verdict is not available from the current selection.", words, unreadCase), nil
	}
	return CheckStateCI{FallbackRepos: repos}, nil
}

func BridgeCIAnswer(ctx context.Context, pool *store.Pool, bucket HeadCIRecords, check displaymodel.CheckBlock,
	name string, at, record delivery.NewestHead, ciMap cichecks.Map, keepExpired, rememberCI bool, supersessions *ciSupersessionReads, words LineWords, unreadCase string,
) (CheckStateCI, error) {
	if bucket.ReadErr != nil {
		unreadCase = CiCaseReadFailed
	}
	if cichecks.IsWholeSuiteJob(name) {
		if bucket.Problem != "" {
			answer := bridgeUnreadCase(check, name, at, bucket.Problem, words, unreadCase)
			if bucket.ReadErr == nil {
				answer.cannotDecide = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: bucket.Problem}
			}
			return answer, nil
		}
		return CheckStateCI{FallbackRepos: CiAbsenceRepos(at.CommitRepo(), record.CommitRepo())}, nil
	}
	selected, runs, problem := bucket.Selection(ciMap, name, !keepExpired, record)
	if problem != "" && (eventSelectionAbsent(selected) || selected.Case == cichecks.CaseReadFailed ||
		selected.Case == "" && selected.Conclusion != "" && delivery.ProofOfCheckRun(selected.Conclusion).Verdict != model.CIStateFail) {
		answer := bridgeUnreadCase(check, name, at, problem, words, unreadCase)
		if bucket.ReadErr == nil {
			answer.cannotDecide = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: problem, Missing: selected.Missing}
		}
		return answer, nil
	}
	answer, err := EventBridgeCIAnswer(ctx, pool, bucket.settled, selected, runs, check, name, at, record.CommitRepo(), rememberCI, supersessions, words, unreadCase)
	if selected.Case == cichecks.CaseAmbiguous && selected.AttemptsUnrecorded {
		answer.cannotDecide = selected
	}
	return answer, err
}

func (s *Server) bridgeCIHeads(ctx context.Context, issue string, reader *ComparisonReader) (map[ciHeadKey]CheckStateHead, error) {
	attributed, err := reader.attributedHeads(ctx, issue)
	if err != nil {
		return nil, err
	}
	subjects, err := CheckStateSubjects(ctx, s.Deps.Store.Pool, attributed)
	if err != nil {
		return nil, err
	}
	heads := make(map[ciHeadKey]CheckStateHead, len(subjects))
	for _, subject := range subjects {
		heads[ciHeadKeyOf(subject.Repo, subject.Head)] = CheckStateHead{
			Repo: subject.Repo, Sha: subject.Head, PullRequests: subject.PullRequests, KeepExpired: !subject.Current,
		}
	}
	for _, head := range attributed {
		if head.Open {
			continue
		}
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		subject, held := heads[key]
		if !held {
			subject = CheckStateHead{Repo: head.CommitRepo(), Sha: head.HeadSHA, KeepExpired: true}
		}
		rowRepo := head.Repo
		if !slices.ContainsFunc(subject.PullRequests, func(pr CheckStatePullRequest) bool {
			return pr.Number == head.Number && strings.EqualFold(pr.RowRepo, rowRepo)
		}) {
			subject.PullRequests = append(subject.PullRequests, CheckStatePullRequest{Number: head.Number, IsFormer: true, RowRepo: rowRepo})
		}
		heads[key] = subject
	}
	return heads, nil
}

// recordAt is h as record's CI record holds it, where record is the repository whose record a check
// reads at h (SelectCIRecords): h itself where record is h's commit repository, and else the head of the
// pull requests at h keyed under record, a parent's, in the parent's record.
func (h CheckStateHead) recordAt(record string) CheckStateHead {
	if strings.EqualFold(record, h.Repo) {
		return h
	}
	at := CheckStateHead{Repo: record, Sha: h.Sha, KeepExpired: true}
	for _, pr := range h.PullRequests {
		if strings.EqualFold(pr.RowRepo, record) {
			at.PullRequests = append(at.PullRequests, pr)
			at.KeepExpired = at.KeepExpired && pr.IsFormer
		}
	}
	return at
}

func (s *Server) readBridgeCIAt(ctx context.Context, subject CheckStateHead, at *ciAtHead,
	check displaymodel.CheckBlock, name string, head, record delivery.NewestHead, listed, verifyPulls bool, supersessions *ciSupersessionReads, words LineWords, unreadCase string,
) (CheckStateCI, error) {
	if verifyPulls {
		numbers := ciRecordNumbers(nil, subject)
		if at.bucket == nil || len(at.bridgePulls) != len(numbers) || slices.ContainsFunc(numbers, func(number int) bool {
			return !slices.Contains(at.bridgePulls, number)
		}) {
			bucket := ReadHeadCIRecords(ctx, s.Deps.CIRecords, subject)
			at.bucket, at.bridgePulls = &bucket, numbers
		}
	} else if at.bucket == nil {
		bucket := ReadHeadCIRecords(ctx, s.Deps.CIRecords, subject)
		at.bucket = &bucket
	}
	if listed && !cichecks.IsWholeSuiteJob(name) {
		selected := at.answers[name]
		if !eventSelectionAbsent(selected) || !selected.AbsenceEligible {
			return EventBridgeCIAnswer(ctx, s.Deps.Store.Pool, false, selected, at.read.byID, check, name, head, record.CommitRepo(), false, supersessions, words, unreadCase)
		}
	}
	if len(at.bridgePulls) > 0 && !slices.Contains(at.bridgePulls, record.Number) {
		record.Number = at.bridgePulls[0]
	}
	return BridgeCIAnswer(ctx, s.Deps.Store.Pool, *at.bucket, check, name, head, record, at.ciMap, subject.KeepExpired, false, supersessions, words, unreadCase)
}

func annotateBridgeCI(results []displaymodel.CheckResult, atHead map[ciHeadKey]*model.CheckCI, fallbackRepos map[ciHeadKey][]string) {
	for i := range results {
		result := &results[i]
		if !result.CIAbsent || result.CommitRepo == nil {
			continue
		}
		counted := false
		for head, repos := range fallbackRepos {
			if FallbackAt(result, head.repo, head.commit, repos...) {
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

type HeadCIRecords struct {
	reads   []CiRecordRead
	Problem string `json:"-" dispatch:"private"`
	settled bool
	Missing bool  `json:"-" dispatch:"private"`
	ReadErr error `json:"-" dispatch:"private"`
}

func CiRecordReadInput(records delivery.CIRecords, head CheckStateHead) (owner, repo, problem string) {
	if records == nil {
		return "", "", "Dispatch runs with no CI bucket, so it holds no verified listener record."
	}
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return "", "", err.Error()
	}
	if len(head.PullRequests) == 0 {
		return "", "", "Dispatch knows no pull request at this head."
	}
	return owner, repo, ""
}

func ReadHeadCIRecords(ctx context.Context, records delivery.CIRecords, head CheckStateHead) HeadCIRecords {
	owner, repo, problem := CiRecordReadInput(records, head)
	if problem != "" {
		return HeadCIRecords{Problem: problem}
	}
	var numbers []int
	for _, pr := range head.PullRequests {
		if !slices.Contains(numbers, pr.Number) {
			numbers = append(numbers, pr.Number)
		}
	}
	reads, err := ReadCIRecords(ctx, records, owner, repo, numbers, head.Sha)
	return HeadCIRecordsOf(reads, err)
}

func HeadCIRecordsOf(reads []CiRecordRead, err error) HeadCIRecords {
	if err != nil {
		return HeadCIRecords{Problem: fmt.Sprintf("Dispatch could not read the listener's CI record: %v.", err), ReadErr: err}
	}
	bucket := HeadCIRecords{reads: reads, settled: listenerAbsenceVerified(reads)}
	var held bool
	for _, read := range reads {
		switch {
		case read.Overflow != nil:
			bucket.Problem = "The listener's CI record overflowed, so it holds no whole run list."
			return bucket
		case read.Held:
			held = true
		}
	}
	if !held {
		bucket.Missing = len(reads) > 0
		bucket.Problem = "The listener's CI bucket holds no record of this head."
	} else if !bucket.settled {
		bucket.Problem = "Not every pull request's listener record has a verified settlement for this commit."
	}
	return bucket
}

func (b HeadCIRecords) gap(noBucket bool) string {
	gap := ciRecordGap(CiRecordedHeadOf(b.reads), noBucket, true)
	if gap != "" {
		return gap
	}
	for _, read := range b.reads {
		if gap := ciRecordGap(CiRecordedHeadOf([]CiRecordRead{read}), false, true); gap != "" {
			return gap
		}
	}
	if !b.settled {
		return "settlement not verified"
	}
	return ""
}

func (b HeadCIRecords) Selection(ciMap cichecks.Map, name string, current bool, at delivery.NewestHead) (cichecks.Answer, map[int64]*CiRun, string) {
	selected, runs := CiSelectRecorded(CiRecordedHeadOf(b.reads), ciMap, []string{name}, current, at)
	answer := selected[name]
	problem := b.Problem
	if answer.Case == cichecks.CaseReadFailed && problem == "" {
		problem = answer.Detail
	}
	return answer, runs, problem
}
