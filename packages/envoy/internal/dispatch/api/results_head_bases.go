package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_head_bases.go builds what a `before_merge` check compares its results with
// (comparisonReader.headBases): the head of each pull request of the check's issue, with the
// subjects a pass must stand at among them. The rest of the comparison, the branches an
// `after_merge` or a `default_branch` check compares with and where each result's commit stands,
// is results_comparison.go's.

// gateOpenHeads is pull request number of repo, whose gate reads, the named-head one and the
// ordinary one, take the repository's open heads from the explicit claims (forIssue). It holds no
// answer: the comparison reader's issueHeads holds each one for a head generation, and a head the
// read learns clears it (clearHeadComparisons).
type gateOpenHeads struct {
	repo   string
	number int
}

func (g *gateOpenHeads) forIssue(ctx context.Context, s *server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	var broadOpen []int
	for _, h := range broad {
		if h.Open && strings.EqualFold(h.Repo, g.repo) {
			broadOpen = append(broadOpen, h.Number)
		}
	}
	return delivery.MergeBotClaimedHeads(ctx, s.deps.Store.Pool, g.repo, issue, g.number, broadOpen)
}

// attributedHeads shares one read per issue and head generation. A read that failed, the gate's
// read of the claims among it, is met as a cause each time it fails; none is kept.
func (c *comparisonReader) attributedHeads(ctx context.Context, issueKey string) ([]delivery.AttributedHead, error) {
	if c.headGeneration != c.fills.generation {
		c.clearHeadComparisons()
	}
	if heads, held := c.issueHeads[issueKey]; held {
		return heads, nil
	}
	heads, err := c.server.deps.Attributor.HeadsAttributedTo(c.server.resultsReadOn(ctx, dependencyIssueHeads), c.server.deps.Store.Pool, issueKey, c.answers)
	if err != nil {
		c.met(readCause{key: causeKey{dependency: dependencyIssueHeads, issue: issueKey}, err: err})
		return heads, err
	}
	if c.gateHeads != nil {
		claimed, err := c.gateHeads.forIssue(ctx, c.server, issueKey, heads)
		if err != nil {
			c.met(readCause{key: causeKey{dependency: dependencyIssueHeads, issue: issueKey}, err: err})
			return nil, err
		}
		heads = slices.DeleteFunc(heads, func(h delivery.AttributedHead) bool {
			return h.Open && strings.EqualFold(h.Repo, c.gateHeads.repo)
		})
		heads = append(heads, claimed...)
	}
	c.issueHeads[issueKey] = heads
	return heads, nil
}

// headBases compares a before_merge check with open and merged pull request heads
// in its scope. Only open heads are subjects while any are open in that scope.
// Otherwise the newest merged head is the only subject, if the order is known.
//
// scope is the repository an ordinary or CI-derived check names in `ci_repo` (ciRepoScope),
// and "" where it names none. Scoped heads are the issue's pull requests in that
// repository alone (repositoryHeads), and each decision here is made within them: whether a
// part is open there, whether a pull request is open there, whether the merged ones there can be
// ordered, and which of them merged last there. A head of another repository is then neither a
// basis nor a subject of the check, nor a part that holds it back, and where the issue has no pull
// request in that repository, the check compares with nothing for the reason nothingReason gives
// an issue with none. A check without branches is not yet due while a part, a pull request in
// another check's branches and that check's `ci_repo` repository where it names one
// (learnPartBranches), is open among those heads: in its own `ci_repo` repository where it names
// one, and in any repository of the issue where it names none. A check's branches then narrow the
// heads to the ones on its branches.
//
// The pull request heads answer whether or not Dispatch can read the repository. A head
// Dispatch holds is a fact about the work whatever the App can see today, so a result at one
// stands at it, and only a result at no head of the list needs the repository read at all
// (commitStands).
//
// Where this read's discovery of a result commit's pull requests failed for the issue, in a
// repository the check reads (discoveryFailedFor: any, for a check of no scope, and that one, for
// a check scoped to one), the pull request the discovery missed may be a head of the check, open
// and so a subject, or a head on its branches, so the comparison is unread for
// model.ReasonReadFailed: beside the bases where there are any, each keeping its state, and beside
// the reason where there are none, since a head the discovery missed would have been one. An open
// part among the heads it did read still makes a whole-issue check not yet due. An unproven head
// (delivery.AttributedHead.Proven) stays a basis, and the comparison keys it as unproven
// (comparison.unproven, unprovenBases).
func (c *comparisonReader) headBases(ctx context.Context, check displaymodel.CheckBlock, scope string) comparison {
	issueKey := check.IssueKey
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		c.log.Warn("dispatch: read the pull request heads of a check's issue", "issue", issueKey, "error", err)
		compared := noBases(model.ReasonReadFailed)
		compared.headReadErr = err
		return compared
	}
	unread := ""
	if c.discoveryFailedFor(issueKey, scope) {
		unread = model.ReasonReadFailed
	}
	if scope != "" {
		heads = repositoryHeads(heads, scope)
		if len(heads) == 0 {
			return c.noHeadBases(ctx, issueKey, unread)
		}
	}
	if len(check.Branches) == 0 {
		if slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool {
			return head.Open && c.isPartHead(issueKey, head)
		}) {
			return noBases(model.ReasonNotYetDue)
		}
	} else {
		branches := check.BranchScope
		if scope == "" {
			// heads is the memo's own (attributedHeads) unless repositoryHeads copied it.
			heads = slices.Clone(heads)
		}
		heads = slices.DeleteFunc(heads, func(head delivery.AttributedHead) bool {
			return !branches.Matches(head.Repo, head.HeadRef)
		})
		if len(heads) == 0 && unread == "" {
			return noBases(model.ReasonNoPullRequestOnBranches)
		}
	}
	if len(heads) == 0 {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	issueRepo, _ := c.repositoryOf(ctx, issueKey)
	open := slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return head.Open })
	ordered := open || c.mergedInOrder(ctx, heads)
	bases, repos, subjects := pullRequestBases(heads, issueRepo, open, ordered)
	if len(bases) == 0 {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	return comparison{bases: bases, headRepos: repos, unread: unread, subjects: subjects, unordered: !ordered, unproven: c.unprovenBases(heads)}
}

// noHeadBases is the comparison of a check that compares with no pull request head: unread for
// unread where this read's discovery failed (headBases), since a head the discovery missed would
// have been one, and the reason nothingReason gives otherwise.
func (c *comparisonReader) noHeadBases(ctx context.Context, issueKey, unread string) comparison {
	if unread == "" {
		return noBases(c.nothingReason(ctx, issueKey))
	}
	compared := noBases(unread)
	compared.unread = unread
	return compared
}

// learnPartBranches parses each check's scope once for this results read and collects, per issue,
// the matchers of its parts: a check's branches within its `ci_repo` repository where it names
// one, so a qualified branch of another repository names no part.
func (c *comparisonReader) learnPartBranches(checks []displaymodel.CheckBlock) {
	for i := range checks {
		check := &checks[i]
		if len(check.Branches) == 0 {
			continue
		}
		check.BranchScope = docs.CheckBranchScope(check.Branches)
		scope := ciRepoScope(*check)
		branches := c.partBranches[check.IssueKey]
		if branches == nil {
			branches = make(model.CheckBranchSet, len(check.BranchScope))
			c.partBranches[check.IssueKey] = branches
		}
		for branch := range check.BranchScope {
			if scope != "" {
				if branch.Repo != "" && !strings.EqualFold(branch.Repo, scope) {
					continue
				}
				branch.Repo = scope
			}
			branches[branch] = struct{}{}
		}
	}
}

// isPartHead is whether head is a part of issueKey: a pull request on a branch some check of the
// issue names, of any `when`, within that check's `ci_repo` repository (learnPartBranches). The
// results read holds a check of the whole issue not yet due while such a head is open, and the
// merge bot's gate takes a pull request at such a head as a part's (gateResultsOf), by this one
// rule.
func (c *comparisonReader) isPartHead(issueKey string, head delivery.AttributedHead) bool {
	parts := c.partBranches[issueKey]
	return len(parts) != 0 && parts.Matches(head.Repo, head.HeadRef)
}

// comparisonKeyFor keeps part checks out of the whole-issue memo entry, including
// when they have no matching head, and a check of any `when` that names a repository in `ci_repo`
// (scope, ciRepoScope) out of the entry of a check that names none or another. Branch names
// contain no whitespace after parsing.
func comparisonKeyFor(check displaymodel.CheckBlock, scope string) comparisonKey {
	key := comparisonKey{issue: check.IssueKey, when: check.When, repo: scope}
	if check.When == docs.CheckWhenBeforeMerge {
		key.branches = strings.Join(check.Branches, " ")
	}
	return key
}

// mergedInOrder reports whether the merged pull request heads in scope can be ordered by when
// they merged. It asks the read's fill for any missing merge times, and meets the cause of a set
// it cannot order.
func (c *comparisonReader) mergedInOrder(ctx context.Context, heads []delivery.AttributedHead) bool {
	rows := make([]delivery.MergeTime, len(heads))
	for index, head := range heads {
		rows[index] = head.MergeTime()
	}
	ordered, causes := c.server.fillMergeTimes(ctx, c.fills, rows)
	c.met(causes...)
	return ordered
}

// repositoryHeads is the rows of heads, the pull request heads of one issue as
// delivery.Attributor.HeadsAttributedTo lists them, whose repository is repo, compared without
// case, in the order heads lists them, in a slice of its own. Each keeps its MergeRank, the merge
// order across the issue, so the lowest among them is the one that merged last in that repository
// (newestMergedHead). So every reader of an issue's heads runs unchanged over one repository's:
// pullRequestBases, and the decisions of whether a pull request is open, whether the merged ones
// can be ordered, and which of them merged last (headBases, issueCIHeads). Both read a check that
// names its repository in `ci_repo` through it, so the heads its CI is read at are the heads its
// comparison names.
func repositoryHeads(heads []delivery.AttributedHead, repo string) []delivery.AttributedHead {
	var own []delivery.AttributedHead
	for _, head := range heads {
		if strings.EqualFold(head.Repo, repo) {
			own = append(own, head)
		}
	}
	return own
}

// newestMergedHead is the index in heads of the merged head of the lowest MergeRank, the one that
// merged last among them by delivery's one merge order, or -1 where none merged. The rank is taken
// across the issue, so it orders any subset of the issue's heads: a repository's
// (repositoryHeads) or a check's branches'.
func newestMergedHead(heads []delivery.AttributedHead) int {
	newest := -1
	for index, head := range heads {
		if !head.Open && (newest < 0 || head.MergeRank < heads[newest].MergeRank) {
			newest = index
		}
	}
	return newest
}

// pullRequestBases is the basis of each of heads, the pull request heads of one issue in the order
// delivery.Attributor.HeadsAttributedTo lists them (headBasis), the repository of each one's row at
// the same index, and among them the subjects, each with the repository of its row: where open,
// some pull request of heads is open, the head of each open one; otherwise, where ordered, the
// merged head with the lowest merge rank (newestMergedHead).
func pullRequestBases(heads []delivery.AttributedHead, issueRepo *string, open, ordered bool) ([]model.CheckBasis, []string, []headSubject) {
	bases := make([]model.CheckBasis, 0, len(heads))
	repos := make([]string, 0, len(heads))
	var subjects []headSubject
	for _, head := range heads {
		basis := headBasis(head, issueRepo)
		bases = append(bases, basis)
		repos = append(repos, head.Repo)
		if open && head.Open {
			subjects = append(subjects, headSubject{basis: basis, repo: head.Repo})
		}
	}
	if !open && ordered {
		if newest := newestMergedHead(heads); newest >= 0 {
			subjects = append(subjects, headSubject{basis: bases[newest], repo: heads[newest].Repo})
		}
	}
	return bases, repos, subjects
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
// a repository it does not resolve to names that repository as its link names it, lowercased
// (AttributedHead.LinkedRepo), whatever issueRepo is, so a reader can tell it from a pull request
// of the same number in the issue's own repository.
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
