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
		if result.CommitStands.Answer == model.CommitAtBasis {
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
		if len(selection.recorded) == 0 || c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			continue
		}
		*result.CommitStands = c.onRecordedBase(ctx, repo, owner.named, result.CommitSHA, selection, *result.CommitStands)
	}
}

func (c *comparisonReader) onRecordedBase(ctx context.Context, repo, named, commit string, selection afterMergeSelection, answer model.ResultCommitStands) model.ResultCommitStands {
	unknown := model.ResultCommitStands{Answer: model.CommitUnknown, Repo: named, Reason: model.ReasonReadFailed}
	for _, base := range selection.recorded {
		if commit == base.commit && commit != "" {
			return atRecordedBase(named, base.branch, commit)
		}
	}
	for _, base := range selection.recorded {
		branch := base.branch
		membership := c.onBranch(ctx, repo, branch, commit)
		// Once the work lands, the default branch has its own required merge.
		if membership != delivery.BranchCarries && selection.merge.state == mergeAbsent {
			branch = selection.branch
			fallback := c.onBranch(ctx, repo, branch, commit)
			if fallback == delivery.BranchCarries || membership == delivery.BranchDoesNotCarry {
				membership = fallback
			}
		}
		if membership == delivery.BranchDoesNotCarry {
			continue
		}
		if membership != delivery.BranchCarries || base.commit == "" {
			answer = unknown
			continue
		}
		switch c.holds(ctx, repo, commit, base.commit) {
		case delivery.Holds:
			return atRecordedBase(named, branch, base.commit)
		case delivery.HoldUnknown:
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
