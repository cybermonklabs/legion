package api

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
	tested, err := s.resultCISubject(ctx, check, sha)
	if err != nil {
		return resolution, err
	}
	if err := s.requireEventCIAbsence(ctx, check, tested); err != nil {
		return resolution, err
	}
	if err := refuseSupersededCIResult(ctx, s.deps.Store.Pool, check, tested.repo, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.repo
	resolution.ciAbsent = true
	return resolution, nil
}

func (s *server) resultCISubject(ctx context.Context, check resolvedCheck, sha string) (checkStateSubject, error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return checkStateSubject{}, err
	}
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, heads)
	if err != nil {
		return checkStateSubject{}, err
	}
	scope := ciRepoScopeOf(check.Attributes.CIRepo)
	var tested *checkStateSubject
	for i := range subjects {
		subject := &subjects[i]
		if subject.head != sha || (scope != "" && scope != subject.repo) {
			continue
		}
		if tested != nil && tested.repo != subject.repo {
			return checkStateSubject{}, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; scope the check with ci_repo", sha, tested.repo, subject.repo))
		}
		tested = subject
	}
	if tested == nil {
		return checkStateSubject{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	return *tested, nil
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
			repo: subject.repo, sha: subject.head, pullRequests: subject.pullRequests,
		}
	}
	for _, head := range attributed {
		if head.Open {
			continue
		}
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		subject, held := heads[key]
		if !held {
			subject = checkStateHead{repo: head.Repo, sha: head.HeadSHA}
		}
		rowRepo := head.RowRepo()
		if !slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
			return pr.number == head.Number && strings.EqualFold(pr.rowRepo, rowRepo)
		}) {
			subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: head.Number, isFormer: true, rowRepo: rowRepo})
		}
		heads[key] = subject
	}
	return heads, nil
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
