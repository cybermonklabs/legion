package checkkit

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GateOpenHeads struct {
	Repo   string `json:"-" dispatch:"private"`
	Number int    `json:"-" dispatch:"private"`
}

func (g *GateOpenHeads) forIssue(ctx context.Context, s *core.Server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	var broadOpen []int
	for _, h := range broad {
		if h.Open && strings.EqualFold(h.RowRepo(), g.Repo) {
			broadOpen = append(broadOpen, h.Number)
		}
	}
	return delivery.MergeBotClaimedHeads(ctx, s.Deps.Store.Pool, g.Repo, issue, g.Number, broadOpen)
}

func (g *GateOpenHeads) Heads(ctx context.Context, s *core.Server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	claimed, err := g.forIssue(ctx, s, issue, broad)
	if err != nil {
		return nil, err
	}
	broad = slices.DeleteFunc(broad, func(h delivery.AttributedHead) bool {
		return h.Open && strings.EqualFold(h.RowRepo(), g.Repo)
	})
	return append(broad, claimed...), nil
}

// JudgedHeads is issueKey's pull request heads as its checks are judged by them: those that q's caller may not see
// included (store.OwnerJudgesChecks).
func (s *Server) JudgedHeads(ctx context.Context, q store.Queryer, issueKey string, answers delivery.HeadAnswers, proposed *delivery.ProposedHeadBasis) (heads []delivery.AttributedHead, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		heads, err = s.Deps.Attributor.HeadsAttributedTo(ctx, q, issueKey, answers, proposed, nil)
		return err
	})
	return heads, err
}

// JudgedSubjects is CheckStateSubjects of heads that an issue's checks are judged by (JudgedHeads).
func JudgedSubjects(ctx context.Context, q store.Queryer, heads []delivery.AttributedHead) (subjects []CheckStateSubject, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		subjects, err = CheckStateSubjects(ctx, q, heads)
		return err
	})
	return subjects, err
}

func (c *ComparisonReader) attributedHeads(ctx context.Context, issueKey string) ([]delivery.AttributedHead, error) {
	if c.headGeneration != c.Fills.Generation {
		c.clearHeadComparisons()
	}
	if heads, held := c.issueHeads[issueKey]; held {
		return heads, nil
	}
	heads, err := Of(c.server).JudgedHeads(ctx, c.server.Deps.Store.Pool, issueKey, c.Answers, nil)
	if err == nil && c.gateHeads != nil {
		heads, err = c.gateHeads.Heads(ctx, c.server, issueKey, heads)
	}
	if err == nil {
		c.issueHeads[issueKey] = heads
	}
	return heads, err
}

func (c *ComparisonReader) headBases(ctx context.Context, check displaymodel.CheckBlock, scope string) comparison {
	issueKey := check.IssueKey
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the pull request heads of a check's issue", append([]any{"issue", issueKey}, apirefusal.LogFields(err)...)...)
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
	issueRepo, _ := c.RepositoryOf(ctx, issueKey)
	open := slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool { return head.Open })
	ordered := open || c.mergedInOrder(ctx, heads)
	bases, subjects := pullRequestBases(heads, issueRepo, open, ordered)
	if len(bases) == 0 {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	return comparison{bases: bases, unread: unread, subjects: subjects, unordered: !ordered}
}

func (c *ComparisonReader) noHeadBases(ctx context.Context, issueKey, unread string) comparison {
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

func (c *ComparisonReader) mergedInOrder(ctx context.Context, heads []delivery.AttributedHead) bool {
	rows := make([]delivery.MergeTime, len(heads))
	for index, head := range heads {
		rows[index] = head.MergeTime()
	}
	// A read of an issue's pull request heads orders them as they are stored, under any name; it walks
	// no merge to a landing and crosses no name, so a refresh asks for each row under its own name
	// and reads it as stored (mergeRepository{}).
	return Of(c.server).fillMergeTimes(ctx, &c.Fills, rows, mergeRepository{})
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
