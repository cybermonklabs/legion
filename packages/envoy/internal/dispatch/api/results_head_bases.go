package api

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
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

// gateOpenHeads is the pull request number and repository whose gate takes its read at the head
// and its read of the asked pull request's stored head (GateReader.resultsOfChecks) from explicit
// claims (forIssue). It holds no answer: the comparison reader's issueHeads holds each one for a
// head generation, and a head the read learns clears it (clearHeadComparisons).
type gateOpenHeads struct {
	repo   string
	number int
}

func (g *gateOpenHeads) forIssue(ctx context.Context, s *server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	var broadOpen []int
	for _, h := range broad {
		if h.Open && strings.EqualFold(h.RowRepo(), g.repo) {
			broadOpen = append(broadOpen, h.Number)
		}
	}
	return delivery.MergeBotClaimedHeads(ctx, s.deps.Store.Pool, g.repo, issue, g.number, broadOpen)
}

// heads is broad, the issue's attributed heads, with its open heads of g's repository replaced by
// the explicit claims (forIssue). The comparison reader's heads of a gate read and the gate's read
// of the asked pull request's stored head (GateReader.resultsOfChecks) both come from it.
func (g *gateOpenHeads) heads(ctx context.Context, s *server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	claimed, err := g.forIssue(ctx, s, issue, broad)
	if err != nil {
		return nil, err
	}
	broad = slices.DeleteFunc(broad, func(h delivery.AttributedHead) bool {
		return h.Open && strings.EqualFold(h.RowRepo(), g.repo)
	})
	return append(broad, claimed...), nil
}

// attributedHeads shares one read per issue and head generation.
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
		if heads, err = c.gateHeads.heads(ctx, c.server, issueKey, heads); err != nil {
			return nil, err
		}
	}
	c.issueHeads[issueKey] = heads
	return heads, nil
}

// headBases compares a before_merge check with the open and merged pull request heads it
// applies to. Only open heads are subjects while any are open; otherwise the newest merged
// head is the only subject, if the order is known.
//
// A repository scope limits both the heads and discovery failures the check reads.
//
// The pull request heads answer whether or not Dispatch can read the repository: a head Dispatch
// holds is a fact about the work whatever the App can see today.
//
// A failed discovery in scope leaves the comparison unread because it may have missed a
// head the check applies to. An unproven head (delivery.AttributedHead.Proven) stays a basis, and
// the comparison keys it as unproven (comparison.unproven, unprovenBases).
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
	if _, valid := checkapply.RepoScope(check.CIRepo); !valid {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	if scope != "" {
		heads = repositoryHeads(heads, scope)
		if len(heads) == 0 {
			return c.noHeadBases(ctx, issueKey, unread)
		}
	}
	hadHeads := len(heads) != 0
	if scope == "" {
		heads = slices.Clone(heads)
	}
	heads = slices.DeleteFunc(heads, func(head delivery.AttributedHead) bool {
		return !slices.Contains(c.appliesTo(issueKey, head.Repo, head.ApplicabilityBranch()), check.BlockID)
	})
	if len(heads) == 0 && unread == "" && (len(check.Branches) != 0 || hadHeads) {
		return noBases(model.ReasonNoPullRequestOnBranches)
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

// comparisonKeyFor separates branch and repository scopes within an issue.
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
//
// The head of a pull request of a fork's parent (AttributedHead.PullRepo) names the parent, the
// repository the pull request is in, as its row does, so a reader sees a pull request that exists;
// its head's commit is of the fork Dispatch learned it through (AttributedHead.Repo), which the
// basis carries apart (model.CheckBasis.HeadRepo) for the placement of a result (resultBasisAt).
func headBasis(head delivery.AttributedHead, issueRepo *string) model.CheckBasis {
	number := head.Number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: head.HeadSHA, PullRequest: &number, Merged: !head.Open}
	switch {
	case head.LinkedRepo != "":
		basis.Repo = head.LinkedRepo
	case head.PullRepo != "":
		basis.Repo, basis.HeadRepo = head.PullRepo, head.Repo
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
