package api

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const afterMergeCurrencyText = "Before a default-branch landing, an after_merge result can have commit_stands at_basis " +
	"at the newest recorded merge or a descendant on that merge's base or the default branch. " +
	"A deleted base does not carry a new commit. The recorded merge keeps its base even after a squash. " +
	"This result basis is not proof of delivery: compared_with and pass_stands still require the default-branch landing. "

// A result can be current on the pull request's own base before that branch
// delivers the work. Only the results routes need this placement. The check's
// compared_with and pass_stands, and therefore close, use the verified landing.
func (c *comparisonReader) placeAfterMergeResults(ctx context.Context, check *displaymodel.CheckBlock) {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid || check.Repo == "" {
		return
	}
	for i := range check.Results {
		result := &check.Results[i]
		if result.CommitStands.Answer != model.CommitOtherCommit {
			continue
		}
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		repo := check.Repo
		if owner.linked != "" {
			repo = owner.linked
		}
		if scope != "" && !strings.EqualFold(scope, repo) {
			continue
		}
		key := [2]string{check.IssueKey, mergeRepoKey(repo, owner.linked != "")}
		selection := c.afterMerges[key]
		if selection.recorded.branch == "" || c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			continue
		}
		if selection.merge.state == mergeHeld && selection.recorded.commit != result.CommitSHA {
			continue
		}
		*result.CommitStands = c.onRecordedBase(ctx, repo, owner.named, result.CommitSHA, selection)
	}
}

func (c *comparisonReader) onRecordedBase(ctx context.Context, repo, named, commit string, selection afterMergeSelection) model.ResultCommitStands {
	other := model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
	unknown := model.ResultCommitStands{Answer: model.CommitUnknown, Repo: named, Reason: model.ReasonReadFailed}
	base := selection.recorded
	if base.commit == "" {
		return unknown
	}
	if commit == base.commit {
		return atRecordedBase(named, base.branch, commit)
	}
	answer := other
	for _, branch := range [...]string{base.branch, selection.branch} {
		switch c.onBranch(ctx, repo, branch, commit) {
		case delivery.BranchCarries:
			switch c.holds(ctx, repo, commit, base.commit) {
			case delivery.Holds:
				return atRecordedBase(named, branch, base.commit)
			case delivery.DoesNotHold:
				return other
			default:
				return unknown
			}
		case delivery.BranchUnknown, delivery.BranchUnseen:
			answer = unknown
		}
	}
	return answer
}

func atRecordedBase(repo, branch, merge string) model.ResultCommitStands {
	return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &model.CheckBasis{
		Kind: model.CheckBasisBranch, Repo: repo, Branch: branch, MergeCommit: merge,
	}}
}

func answerCompatibilityCurrency(checks []displaymodel.CheckBlock, at string) {
	if at != noCommitNamed {
		return
	}
	for index := range checks {
		for result := range checks[index].Results {
			checks[index].Results[result].Currency = compatibilityCurrency(checks[index].Results[result])
		}
	}
}

func compatibilityCurrency(result displaymodel.CheckResult) string {
	if result.CommitStands == nil || result.CheckWordsMoved == nil {
		return ""
	}
	switch result.CommitStands.Answer {
	case model.CommitOtherCommit:
		return model.CurrencyOlder
	case model.CommitAtBasis:
		switch {
		case *result.CheckWordsMoved:
			return model.CurrencyOlder
		case standingCommit(result) == model.CommitAtBasis:
			return model.CurrencyCurrent
		}
	}
	return ""
}
