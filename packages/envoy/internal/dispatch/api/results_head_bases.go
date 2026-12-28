package api

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func (c *comparisonReader) attributedHeads(ctx context.Context, issueKey string) ([]delivery.AttributedHead, error) {
	if c.headGeneration != c.fills.generation {
		c.clearHeadComparisons()
	}
	if heads, held := c.issueHeads[issueKey]; held {
		return heads, nil
	}
	heads, err := c.server.deps.Attributor.HeadsAttributedTo(ctx, c.server.deps.Store.Pool, issueKey, c.answers, nil, nil)
	if err == nil && c.gateHeads != nil {
		heads, err = c.gateHeads.heads(ctx, c.server, issueKey, heads)
	}
	if err == nil {
		c.issueHeads[issueKey] = heads
	}
	return heads, err
}

func (c *comparisonReader) headBases(ctx context.Context, check displaymodel.CheckBlock, scope string) comparison {
	issueKey := check.IssueKey
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a check's issue", "issue", issueKey, "error", err)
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
	eligible := make([]delivery.AttributedHead, 0, len(heads))
	var applicability []bool
	if c.gateHeads == nil && len(check.Branches) == 0 {
		applicability = make([]bool, len(heads))
	}
	for index, head := range heads {
		applies := slices.Contains(c.checksApplyingToHead(issueKey, head.Repo, head.ApplicabilityBranch()), check.BlockID)
		if applies {
			eligible = append(eligible, head)
		}
		if applicability != nil {
			applicability[index] = applies
		}
	}
	issueRepo, _ := c.repositoryOf(ctx, issueKey)
	var compared comparison
	switch {
	case len(eligible) > 0:
		open := slices.ContainsFunc(eligible, func(head delivery.AttributedHead) bool { return head.Open })
		ordered := open || c.mergedInOrder(ctx, eligible)
		bases, subjects := pullRequestBases(eligible, issueRepo, open, ordered)
		compared = comparison{bases: bases, unread: unread, subjects: subjects, unordered: !ordered}
	case unread == "" && (len(check.Branches) != 0 || len(heads) != 0):
		compared = noBases(model.ReasonNoPullRequestOnBranches)
	default:
		compared = c.noHeadBases(ctx, issueKey, unread)
	}
	if applicability != nil && len(heads) > len(eligible) {
		compared.visibleHeads = make([]model.CheckBasis, 0, len(heads))
		for index, head := range heads {
			basis := headBasis(head, issueRepo)
			basis.Applicability = model.CheckBasisExcluded
			if applicability[index] {
				basis.Applicability = model.CheckBasisApplicable
			}
			compared.visibleHeads = append(compared.visibleHeads, basis)
		}
	}
	return compared
}

func (c *comparisonReader) noHeadBases(ctx context.Context, issueKey, unread string) comparison {
	if unread == "" {
		return noBases(c.nothingReason(ctx, issueKey))
	}
	compared := noBases(unread)
	compared.unread = unread
	return compared
}

func comparisonKeyFor(check displaymodel.CheckBlock, scope string) comparisonKey {
	key := comparisonKey{issue: check.IssueKey, when: check.When, repo: scope}
	if check.When == docs.CheckWhenBeforeMerge {
		key.branches = strings.Join(check.Branches, " ")
	}
	return key
}

func (c *comparisonReader) mergedInOrder(ctx context.Context, heads []delivery.AttributedHead) bool {
	rows := make([]delivery.MergeTime, len(heads))
	for index, head := range heads {
		rows[index] = head.MergeTime()
	}
	return c.server.fillMergeTimes(ctx, c.fills, rows)
}

func repositoryHeads(heads []delivery.AttributedHead, repo string) []delivery.AttributedHead {
	var own []delivery.AttributedHead
	for _, head := range heads {
		if strings.EqualFold(head.Repo, repo) {
			own = append(own, head)
		}
	}
	return own
}

func newestMergedHead(heads []delivery.AttributedHead) int {
	newest := -1
	for index, head := range heads {
		if !head.Open && (newest < 0 || head.MergeRank < heads[newest].MergeRank) {
			newest = index
		}
	}
	return newest
}

func pullRequestBases(heads []delivery.AttributedHead, issueRepo *string, open, ordered bool) ([]model.CheckBasis, []headSubject) {
	bases := make([]model.CheckBasis, 0, len(heads))
	var subjects []headSubject
	for _, head := range heads {
		basis := headBasis(head, issueRepo)
		basis.Applicability = model.CheckBasisApplicable
		bases = append(bases, basis)
		if open && head.Open {
			subjects = append(subjects, headSubject{basis: basis, repo: head.Repo})
		}
	}
	if !open && ordered {
		if newest := newestMergedHead(heads); newest >= 0 {
			subjects = append(subjects, headSubject{basis: bases[newest], repo: heads[newest].Repo})
		}
	}
	return bases, subjects
}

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
