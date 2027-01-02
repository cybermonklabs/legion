package checkkit

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// HasOrdinaryResult reports whether any of results is an OrdinaryResult.
func HasOrdinaryResult(results []displaymodel.CheckResult) bool {
	return slices.ContainsFunc(results, OrdinaryResult)
}

// OrdinaryResult reports whether result makes its check ordinary: a result that is not a CI
// absence, recorded against the check's words as they stand. A result whose check words moved is
// the check's history, so a check that gained ci_check after it reads as CI. A result whose words
// were not compared counts as recorded against the words as they stand.
func OrdinaryResult(result displaymodel.CheckResult) bool {
	return !result.CIAbsent && (result.CheckWordsMoved == nil || !*result.CheckWordsMoved)
}

func HasCIAbsenceAt(check *displaymodel.CheckBlock, repo, sha string) bool {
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

func EventBridgeCIAnswer(ctx context.Context, pool *store.Pool, verified bool, selected cichecks.Answer, runs map[int64]*core.CiRun,
	check displaymodel.CheckBlock, name string, at delivery.NewestHead, rememberCI bool, supersessions *ciSupersessionReads, unreadCase string,
) (CheckStateCI, error) {
	if cichecks.IsWholeSuiteJob(name) {
		if verified {
			return CheckStateCI{}, nil
		}
		return bridgeUnreadCase(check, name, at, EventAbsenceDetail(selected), unreadCase), nil
	}
	if !eventSelectionAbsent(selected) {
		if marker := EventBridgeMarker(selected); rememberCI && marker.Id != 0 {
			if err := markCISupersession(ctx, pool, &check, strings.ToLower(at.Repo), at.HeadSHA, marker); err != nil {
				return CheckStateCI{}, err
			}
		}
		answer, result := CiAnswerOfSelection(check, name, at, selected, runs, unreadCase)
		return CheckStateCI{Ci: answer, Result: result}, nil
	}
	if !verified || !selected.AbsenceEligible {
		return bridgeUnreadCase(check, name, at, EventAbsenceDetail(selected), unreadCase), nil
	}
	superseded := slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CISuperseded != 0 && fallbackAt(&result, at.Repo, at.HeadSHA) && sameFallbackWords(&result)
	})
	if !superseded {
		var err error
		superseded, err = supersessions.superseded(ctx, pool, &check, at.Repo, at.HeadSHA)
		if err != nil {
			return CheckStateCI{}, err
		}
	}
	if superseded {
		return bridgeUnreadCase(check, name, at, "The named CI job superseded the agent's result, but its verdict is not available from the current selection.", unreadCase), nil
	}
	return CheckStateCI{}, nil
}

func (s *Server) bridgeCIHeads(ctx context.Context, issue string, reader *ComparisonReader) (map[CiHeadKey]CheckStateHead, error) {
	attributed, err := reader.attributedHeads(ctx, issue)
	if err != nil {
		return nil, err
	}
	subjects, err := CheckStateSubjects(ctx, s.Deps.Store.Pool, attributed)
	if err != nil {
		return nil, err
	}
	heads := make(map[CiHeadKey]CheckStateHead, len(subjects))
	for _, subject := range subjects {
		heads[ciHeadKeyOf(subject.Repo, subject.Head)] = CheckStateHead{
			Repo: subject.Repo, Sha: subject.Head, PullRequests: subject.PullRequests,
		}
	}
	for _, head := range attributed {
		if head.Open {
			continue
		}
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		subject, held := heads[key]
		if !held {
			subject = CheckStateHead{Repo: head.Repo, Sha: head.HeadSHA}
		}
		rowRepo := head.RowRepo()
		if !slices.ContainsFunc(subject.PullRequests, func(pr checkStatePullRequest) bool {
			return pr.Number == head.Number && strings.EqualFold(pr.RowRepo, rowRepo)
		}) {
			subject.PullRequests = append(subject.PullRequests, checkStatePullRequest{Number: head.Number, IsFormer: true, RowRepo: rowRepo})
		}
		heads[key] = subject
	}
	return heads, nil
}

func annotateBridgeCI(results []displaymodel.CheckResult, atHead map[CiHeadKey]*model.CheckCI) {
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
