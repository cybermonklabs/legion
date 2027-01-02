package checkkit

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (c *ComparisonReader) prefetchBranchComparisons(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != NoCommitNamed {
		return
	}
	var keys [][3]string
	planned := map[[3]string]bool{}
	for index := range checks {
		check := &checks[index]
		if check.When == docs.CheckWhenBeforeMerge || len(check.Results) == 0 {
			continue
		}
		compared := c.comparisonOf(ctx, check)
		if compared.mergeUnread != "" {
			continue
		}
		for _, result := range check.Results {
			if c.leavesOut(result) {
				continue
			}
			if _, decided := c.standsWithoutBranch(ctx, *check, compared, result); decided {
				continue
			}
			target, _, decided := c.branchTargetOf(ctx, *check, compared, result)
			if decided || target.exact {
				continue
			}
			key := [3]string{target.repo, target.basis.Branch, result.CommitSHA}
			row := [3]string{strings.ToLower(target.repo), target.basis.Branch, result.CommitSHA}
			if _, answered := c.Commits[key]; answered || planned[row] {
				continue
			}
			if branch, read := c.defaultBranchIn(ctx, target.repo); read != delivery.RepositoryReadable || branch != target.basis.Branch {
				continue
			}
			planned[row] = true
			keys = append(keys, key)
		}
	}
	if len(keys) < 2 {
		return
	}
	var carry *delivery.BranchCarry
	if c.ReadOnly {
		carry = &c.Carried
	}
	reads := make([]*delivery.BranchComparison, len(keys))
	fetchSideBySide(ctx, resultsReadConcurrency, len(keys), func(fetchCtx context.Context, index int) {
		key := keys[index]
		reads[index] = c.server.Branches.PrefetchDefaultBranchCommit(
			fetchCtx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(),
			c.Answers, carry, key[0], key[1], key[2], Of(c.server).ResultsNow())
	})
	c.branchFetches = make(map[[3]string]*delivery.BranchComparison, len(keys))
	for index, key := range keys {
		if reads[index] != nil {
			c.branchFetches[key] = reads[index]
		}
	}
}

func (c *ComparisonReader) commitStands(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	if stands, decided := c.standsWithoutBranch(ctx, check, compared, result); decided {
		return stands
	}
	target, stands, decided := c.branchTargetOf(ctx, check, compared, result)
	if decided {
		return stands
	}
	return c.onNamedBranch(ctx, check, target, result)
}

func (c *ComparisonReader) standsWithoutBranch(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) (stands model.ResultCommitStands, decided bool) {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}, true
	}
	var scopedLinked string
	if scope != "" {
		scopedLinked = c.rowRepository(ctx, check.IssueKey, result.CommitRepo)
		repo := c.spelledOnce(scopedLinked)
		if repo == "" {
			own, answered := c.RepositoryOf(ctx, check.IssueKey)
			if !answered {
				return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}, true
			}
			if own != nil {
				repo = *own
			}
		}
		if !strings.EqualFold(scope, repo) {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}, true
		}
	}
	if basis := compared.derivedAt(result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}, true
	}
	if basis := c.resultBasisAt(ctx, check.IssueKey, compared.bases, result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}, true
	}
	if compared.unread == "" && compared.mergeUnread == "" {
		switch compared.reason {
		case model.ReasonNoPullRequestOrBranch, model.ReasonNotMerged, model.ReasonNoPullRequestOnBranches:
			return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: scopedLinked}, true
		case model.ReasonRepositoryUnreadable, model.ReasonNoGitHubReader, model.ReasonReadFailed:
			stands := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason}
			if check.When != docs.CheckWhenBeforeMerge {
				stands.Repo = scopedLinked
			}
			return stands, true
		}
	}
	if c.at != NoCommitNamed {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}, true
	}
	if check.When == docs.CheckWhenBeforeMerge || compared.mergeUnread != "" {
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		if owner.linked != "" && core.RepositoryNotSeen(owner.read) {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: branchReadReason(owner.read), Repo: owner.named}, true
		}
		if unread := cmp.Or(compared.mergeUnread, compared.unread); unread != "" {
			stands := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: unread}
			if owner.linked != "" && c.discoveryFailedFor(check.IssueKey, strings.ToLower(owner.linked)) {
				stands.Repo = owner.named
			}
			return stands, true
		}
		if owner.linked != "" {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}, true
		}
		if reason := c.nothingReason(ctx, check.IssueKey); reason != model.ReasonNoPullRequestOrBranch {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason}, true
		}
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}, true
	}
	return model.ResultCommitStands{}, false
}

func (c comparison) derivedAt(result displaymodel.CheckResult) *model.CheckBasis {
	for _, subject := range c.subjects {
		if read := c.ci[ciHeadKeyOf(subject.repo, subject.basis.Commit)]; read != nil && read.Result != "" && read.Result == result.ID {
			basis := subject.basis
			return &basis
		}
	}
	return nil
}

func basisAt(bases []model.CheckBasis, stands func(model.CheckBasis) bool) *model.CheckBasis {
	at := slices.IndexFunc(bases, func(basis model.CheckBasis) bool { return !basis.Merged && stands(basis) })
	if at < 0 {
		at = slices.IndexFunc(bases, stands)
	}
	if at < 0 {
		return nil
	}
	found := bases[at]
	return &found
}

func (c *ComparisonReader) resultBasisAt(ctx context.Context, issueKey string, bases []model.CheckBasis, result displaymodel.CheckResult) *model.CheckBasis {
	atCommit := func(basis model.CheckBasis) bool { return basis.Commit == result.CommitSHA }
	found := basisAt(bases, atCommit)
	if found == nil || found.Kind == model.CheckBasisNamed {
		return found
	}
	if own, answered := c.RepositoryOf(ctx, issueKey); !answered || own == nil {
		return found
	}
	repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
	return basisAt(bases, func(basis model.CheckBasis) bool {
		if !atCommit(basis) {
			return false
		}
		against := basis.Repo
		if basis.HeadRepo != "" {
			against = c.commitRepositoryName(ctx, issueKey, &basis.HeadRepo)
		}
		return strings.EqualFold(against, repo)
	})
}

type branchTarget struct {
	repo, named string
	rowNamed    bool
	basis       model.CheckBasis
	merge       mergeAnswer
	exact       bool
}

func (c *ComparisonReader) branchTargetOf(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) (target branchTarget, stands model.ResultCommitStands, decided bool) {
	exactRefs := compared.exactRefs
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return branchTarget{}, model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}, true
	}
	target.repo = compared.at.asked(*repo)
	owner := c.branchCommitRepositoryOf(ctx, check.IssueKey, result.CommitRepo, result.CommitRepoID, compared.at)
	if owner.other {
		return branchTarget{}, model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}, true
	}
	if owner.linked != "" {
		namesRepository := func(basis model.CheckBasis) bool {
			return strings.EqualFold(basis.Repo, owner.named)
		}
		target.rowNamed = !slices.ContainsFunc(compared.bases, namesRepository) &&
			!slices.ContainsFunc(compared.linked, namesRepository)
		compared = c.linkedBranchBases(ctx, check, owner.linked)
		if len(compared.bases) == 0 {
			if compared.reason == model.ReasonNotMerged {
				return branchTarget{}, model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}, true
			}
			return branchTarget{}, model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason, Repo: owner.named}, true
		}
		target.repo, target.named = owner.linked, owner.named
	}
	if compared.unread != "" {
		return branchTarget{}, model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.unread, Repo: target.named}, true
	}
	if len(compared.bases) == 0 || compared.branchMerge.state == mergeAbsent {
		return branchTarget{}, model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: target.named}, true
	}
	target.basis, target.merge = compared.bases[0], compared.branchMerge
	target.exact = exactRefs[[3]string{strings.ToLower(target.repo), target.basis.Branch, result.CommitSHA}]
	return target, model.ResultCommitStands{}, false
}

func (c *ComparisonReader) onNamedBranch(
	ctx context.Context, check displaymodel.CheckBlock, target branchTarget, result displaymodel.CheckResult,
) model.ResultCommitStands {
	walked, named, basis, merge := target.repo, target.named, target.basis, target.merge
	defaultBranch, read := c.defaultBranchIn(ctx, walked)
	var answer delivery.BranchAnswer
	if target.exact {
		answer = c.onExactBranch(ctx, walked, basis.Branch, result.CommitSHA)
	} else {
		answer = c.onBranch(ctx, walked, basis.Branch, result.CommitSHA)
	}
	if check.When == CheckWhenAfterMerge && core.RepositoryNotSeen(read) &&
		answer == delivery.BranchUnknown && merge.state != mergeUnknown {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: branchReadReason(read), Repo: named}
	}
	if answer == delivery.BranchCarries {
		switch merge.state {
		case mergeUnknown:
			answer = delivery.BranchUnknown
		case mergeHeld:
			switch c.holds(ctx, walked, result.CommitSHA, merge.commit) {
			case delivery.DoesNotHold:
				answer = delivery.BranchDoesNotCarry
			case delivery.HoldUnknown:
				answer = delivery.BranchUnknown
			}
		}
		if answer == delivery.BranchCarries {
			if target.rowNamed {
				basis.Repo = named
			}
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &basis}
		}
	}
	if answer == delivery.BranchUnknown || answer == delivery.BranchUnseen || defaultBranch == noDefaultBranchNamed {
		reason := model.ReasonReadFailed
		if core.RepositoryNotSeen(read) && answer != delivery.BranchUnknown {
			reason = branchReadReason(read)
		}
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason, Repo: named}
	}
	return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
}

func (c *ComparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	if compared, memoized := c.Commits[memo]; memoized {
		c.Used.Commits[memo] = compared
		return compared.Answer
	}
	var carry *delivery.BranchCarry
	write := Of(c.server).BranchWrite()
	if c.ReadOnly {
		carry, write = &c.Carried, nil
	}
	answer, stored := c.server.Branches.ObserveCommitOnBranch(
		ctx, write, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), c.Answers,
		carry, repo, branch, sha, Of(c.server).ResultsNow(), c.branchFetches[memo])
	delete(c.branchFetches, memo)
	c.Commits[memo] = core.ComparedBranchCommit{Answer: answer, Stored: stored}
	c.Used.Commits[memo] = c.Commits[memo]
	return answer
}

func (c *ComparisonReader) onExactBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	key := [3]string{repo, branch, sha}
	if answer, ok := c.ExactCommits[key]; ok {
		return answer
	}
	contains, err := Of(c.server).ExactResultCommitOnBranch(ctx, repo, branch, sha)
	answer := delivery.BranchUnknown
	if err == nil {
		answer = delivery.BranchDoesNotCarry
		if contains {
			answer = delivery.BranchCarries
		}
	}
	c.ExactCommits[key] = answer
	return answer
}

// supersessionBranchCommits is the branch commits the superseded results of check are compared at
// exactly (onExactBranch), each under the name of the repository its result names as a read on a
// branch tells it (branchCommitRepositoryOf), with at the issue's own repository as its read took it.
func (c *ComparisonReader) supersessionBranchCommits(ctx context.Context, check displaymodel.CheckBlock, live bool, at mergeRepository) map[[3]string]bool {
	if live || check.When != CheckWhenAfterMerge && check.When != CheckWhenDefaultBranch {
		return nil
	}
	own := at.asked(check.Repo)
	var commits map[[3]string]bool
	for _, result := range check.Results {
		if result.Supersession == nil || result.Retracted != nil {
			continue
		}
		named, told := c.branchRowRepository(ctx, check.IssueKey, result.CommitRepo, result.CommitRepoID, at)
		if !told {
			continue
		}
		if commits == nil {
			commits = make(map[[3]string]bool)
		}
		repo := cmp.Or(named, own)
		commits[[3]string{strings.ToLower(repo), result.Supersession.LaterContext.Branch, result.CommitSHA}] = true
	}
	return commits
}
