package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_head_bases.go builds what a `before_merge` check compares its results with
// (comparisonReader.headBases): the head of each pull request of the check's issue, with the
// subjects a pass must stand at among them. The rest of the comparison, the branches an
// `after_merge` or a `default_branch` check compares with and where each result's commit stands,
// is results_comparison.go's.

// attributedHeads shares one read per issue and head generation.
func (c *comparisonReader) attributedHeads(ctx context.Context, issueKey string) ([]delivery.AttributedHead, error) {
	if c.headGeneration != c.fills.generation {
		c.clearHeadComparisons()
	}
	if heads, held := c.issueHeads[issueKey]; held {
		return heads, nil
	}
	heads, err := c.server.deps.Attributor.HeadsAttributedTo(ctx, c.server.deps.Store.Pool, issueKey, c.answers)
	if err == nil {
		c.issueHeads[issueKey] = heads
	}
	return heads, err
}

// headBases compares a before_merge check with open and merged pull request heads
// in its scope. Only open heads are subjects while any are open in that scope.
// Otherwise the newest merged head is the only subject, if the order is known.
//
// The pull request heads answer whether or not Dispatch can read the repository. A head
// Dispatch holds is a fact about the work whatever the App can see today, so a result at one
// stands at it, and only a result at no head of the list needs the repository read at all
// (commitStands).
func (c *comparisonReader) headBases(ctx context.Context, check model.CheckBlock) comparison {
	issueKey := check.IssueKey
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a check's issue", "issue", issueKey, "error", err)
		compared := noBases(model.ReasonReadFailed)
		compared.headReadErr = err
		return compared
	}
	scoped := len(check.Branches) != 0
	if scoped {
		scope := c.canonicalBranchScope(check.BranchScope)
		heads = slices.DeleteFunc(slices.Clone(heads), func(head delivery.AttributedHead) bool {
			return !scope.Matches(head.Repo, head.HeadRef)
		})
		if len(heads) == 0 {
			return noBases(model.ReasonNoPullRequestOnBranches)
		}
	} else if parts := c.partBranches[issueKey]; len(parts) != 0 && slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool {
		return head.Open && parts.Matches(head.Repo, head.HeadRef)
	}) {
		return noBases(model.ReasonNotYetDue)
	}
	if len(heads) == 0 {
		return noBases(c.nothingReason(ctx, issueKey))
	}
	issueRepo, _ := c.repositoryOf(ctx, issueKey)
	open := slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return head.Open })
	ordered := true
	if !open {
		ordered = c.mergedInOrder(ctx, heads)
	}
	bases, subjects := pullRequestBases(heads, issueRepo, open, ordered)
	return comparison{bases: bases, subjects: subjects, unordered: !ordered}
}

// learnPartBranches collects the branch scopes read by docs.CheckBlockOf for each issue.
func (c *comparisonReader) learnPartBranches(checks []model.CheckBlock) {
	for i := range checks {
		check := &checks[i]
		if len(check.Branches) == 0 {
			continue
		}
		branches := c.partBranches[check.IssueKey]
		if branches == nil {
			branches = make(model.CheckBranchSet, len(check.BranchScope))
			c.partBranches[check.IssueKey] = branches
		}
		for branch := range check.BranchScope {
			branches[c.canonicalCheckBranch(branch)] = struct{}{}
		}
	}
}

// canonicalCheckBranch names a qualified entry's repository as heads are stored, under the
// current name of a renamed repository, lowercased as CheckBranchSet.Matches compares it.
func (c *comparisonReader) canonicalCheckBranch(branch model.CheckBranch) model.CheckBranch {
	if branch.Repo != "" {
		branch.Repo = strings.ToLower(c.server.deps.Renames.Canonical(branch.Repo))
	}
	return branch
}

// canonicalBranchScope copies the parsed scope only if a repository was renamed.
func (c *comparisonReader) canonicalBranchScope(scope model.CheckBranchSet) model.CheckBranchSet {
	var renamed model.CheckBranchSet
	for branch := range scope {
		canonical := c.canonicalCheckBranch(branch)
		if canonical == branch {
			continue
		}
		if renamed == nil {
			renamed = maps.Clone(scope)
		}
		delete(renamed, branch)
		renamed[canonical] = struct{}{}
	}
	if renamed != nil {
		return renamed
	}
	return scope
}

// comparisonKeyFor keeps part checks out of the whole-issue memo entry, including
// when they have no matching head. Branch names contain no whitespace after parsing.
func comparisonKeyFor(check model.CheckBlock) comparisonKey {
	key := comparisonKey{issue: check.IssueKey, when: check.When}
	if check.When == docs.CheckWhenBeforeMerge {
		key.branches = strings.Join(check.Branches, " ")
	}
	return key
}

// mergedInOrder reports whether the merged pull request heads in scope can be ordered by when
// they merged. It asks the read's fill for any missing merge times.
func (c *comparisonReader) mergedInOrder(ctx context.Context, heads []delivery.AttributedHead) bool {
	rows := make([]delivery.MergeTime, len(heads))
	for index, head := range heads {
		rows[index] = head.MergeTime()
	}
	return c.server.fillMergeTimes(ctx, c.fills, rows)
}

// pullRequestBases is the basis of each of heads, the pull request heads of one issue in the order
// delivery.Attributor.HeadsAttributedTo lists them (headBasis), and among them the subjects, each
// with the repository of its row: where open, some pull request of heads is open, the head of each
// open one; otherwise, where ordered, the merged head with the lowest merge rank.
func pullRequestBases(heads []delivery.AttributedHead, issueRepo *string, open, ordered bool) ([]model.CheckBasis, []headSubject) {
	bases := make([]model.CheckBasis, 0, len(heads))
	var subjects []headSubject
	newestMerged := -1
	for index, head := range heads {
		basis := headBasis(head, issueRepo)
		bases = append(bases, basis)
		switch {
		case open && head.Open:
			subjects = append(subjects, headSubject{basis: basis, repo: head.Repo})
		case !open && (newestMerged < 0 || head.MergeRank < heads[newestMerged].MergeRank):
			newestMerged = index
		}
	}
	if newestMerged >= 0 && ordered {
		subjects = append(subjects, headSubject{basis: bases[newestMerged], repo: heads[newestMerged].Repo})
	}
	return bases, subjects
}

// headBasis is one stored pull request head as the surface names it: the commit, the pull
// request's number, whether it merged (its row is not open, so the commit is its final head),
// and when Dispatch last learned that head with the kind of time it is. The later of the two
// times wins, so a head a webhook moved after the last complete read prints GitHub's own update
// time, named model.BasisLearnedUpdatedAt, and never an older read time. A row carrying neither
// time names none.
//
// issueRepo is the repository the check's issue resolves to (repositoryOf). A head of a pull
// request in another repository, which an issue's link makes its own (R19), names its repository
// beside its number, compared without case (R18); a head of the issue's own repository names
// none, and nor does any head where Dispatch cannot name the issue's repository (a nil issueRepo),
// so each prints with its number alone, as before. The head of a pull request the issue links in
// a repository it does not resolve to names that repository under the canonical name the link is
// read by (AttributedHead.LinkedRepo), whatever issueRepo is, so a reader can tell it from a pull
// request of the same number in the issue's own repository.
func headBasis(head delivery.AttributedHead, issueRepo *string) model.CheckBasis {
	number := head.Number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: head.HeadSHA, PullRequest: &number, Merged: !head.Open}
	switch {
	case head.LinkedRepo != "":
		basis.Repo = head.LinkedRepo
	case issueRepo != nil && !strings.EqualFold(head.Repo, *issueRepo):
		basis.Repo = head.Repo
	}
	switch {
	case head.EventAt != nil && (head.CheckedAt == nil || head.EventAt.After(*head.CheckedAt)):
		basis.LearnedAt = &model.BasisLearnedAt{At: *head.EventAt, Kind: model.BasisLearnedUpdatedAt}
	case head.CheckedAt != nil:
		basis.LearnedAt = &model.BasisLearnedAt{At: *head.CheckedAt, Kind: model.BasisLearnedReadAt}
	}
	return basis
}
