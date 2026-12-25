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

func (g *gateOpenHeads) heads(ctx context.Context, s *server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	claimed, err := g.forIssue(ctx, s, issue, broad)
	if err != nil {
		return nil, err
	}
	// A claimed row the issue's own heads also hold is the same pull request at the same head: it keeps
	// that row's proof (#11645), which the claim read does not carry, so the gate chooses a commit's
	// CI head (delivery.CIHeadFor) as the results read does.
	for index := range claimed {
		if slices.ContainsFunc(broad, func(h delivery.AttributedHead) bool {
			return h.Open && h.Proven && h.Number == claimed[index].Number && strings.EqualFold(h.Repo, claimed[index].Repo) &&
				h.HeadSHA == claimed[index].HeadSHA
		}) {
			claimed[index].Proven = true
		}
	}
	broad = slices.DeleteFunc(broad, func(h delivery.AttributedHead) bool {
		return h.Open && strings.EqualFold(h.Repo, g.repo)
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
		return !slices.Contains(c.appliesTo(issueKey, head.Repo, head.HeadRepo, head.ApplicabilityBranch(), head.HeadRef), check.BlockID)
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
	ordered, causes := c.server.fillMergeTimes(ctx, c.fills, rows)
	c.met(causes...)
	return ordered
}

func repositoryHeads(heads []delivery.AttributedHead, repo string) []delivery.AttributedHead {
	var own []delivery.AttributedHead
	for _, head := range heads {
		if head.Names(repo) {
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

func pullRequestBases(heads []delivery.AttributedHead, issueRepo *string, open, ordered bool) ([]model.CheckBasis, []string, []headSubject) {
	bases := make([]model.CheckBasis, 0, len(heads))
	repos := make([]string, 0, len(heads))
	var subjects []headSubject
	for _, head := range heads {
		basis := headBasis(head, issueRepo)
		bases = append(bases, basis)
		repos = append(repos, head.Repo)
		if open && head.Open {
			subjects = append(subjects, headSubject{basis: basis, repo: head.Repo, headRepo: head.HeadRepo, proven: head.Proven})
		}
	}
	if !open && ordered {
		if newest := newestMergedHead(heads); newest >= 0 {
			subjects = append(subjects, headSubject{basis: bases[newest], repo: heads[newest].Repo, headRepo: heads[newest].HeadRepo, proven: heads[newest].Proven})
		}
	}
	return bases, repos, subjects
}

func headBasis(head delivery.AttributedHead, issueRepo *string) model.CheckBasis {
	number := head.Number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Commit: head.HeadSHA, PullRequest: &number, Merged: !head.Open}
	switch {
	case head.LinkedRepo != "":
		basis.Repo = head.LinkedRepo
	case head.HeadRepo != "" && !strings.EqualFold(head.HeadRepo, head.Repo),
		issueRepo != nil && !strings.EqualFold(head.Repo, *issueRepo):
		// A parent's pull request is named by its repository whatever the issue resolves to, as the
		// release before named a read-through row; another repository's, where the issue has one.
		basis.Repo = head.Repo
	}
	if head.HeadRepo != "" && !strings.EqualFold(head.HeadRepo, head.Repo) {
		basis.HeadRepo = head.HeadRepo
	}
	switch {
	case head.EventAt != nil && (head.CheckedAt == nil || head.EventAt.After(*head.CheckedAt)):
		basis.LearnedAt = &model.BasisLearnedAt{At: *head.EventAt, Kind: model.BasisLearnedUpdatedAt}
	case head.CheckedAt != nil:
		basis.LearnedAt = &model.BasisLearnedAt{At: *head.CheckedAt, Kind: model.BasisLearnedReadAt}
	}
	return basis
}
