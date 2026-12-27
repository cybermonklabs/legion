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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type gateOpenHeads struct {
	repo   string
	number int
}

func (g *gateOpenHeads) forIssue(ctx context.Context, q store.Queryer, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	var broadOpen []int
	for _, h := range broad {
		if h.Open && strings.EqualFold(h.RowRepo(), g.repo) {
			broadOpen = append(broadOpen, h.Number)
		}
	}
	return delivery.MergeBotClaimedHeads(ctx, q, g.repo, issue, g.number, broadOpen)
}

func (g *gateOpenHeads) heads(ctx context.Context, s *server, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	return g.headsOn(ctx, s.deps.Store.Pool, issue, broad)
}

func (g *gateOpenHeads) headsOn(ctx context.Context, q store.Queryer, issue string, broad []delivery.AttributedHead) ([]delivery.AttributedHead, error) {
	claimed, err := g.forIssue(ctx, q, issue, broad)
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
<<<<<<< 05a4f6ee
	heads, err := c.readAttributedHeads(ctx, issueKey)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	heads, err := c.server.deps.Attributor.HeadsAttributedTo(ctx, c.server.deps.Store.Pool, issueKey, c.answers, nil)
	if err == nil && c.gateHeads != nil {
		heads, err = c.gateHeads.heads(ctx, c.server, issueKey, heads)
	}
=======
	heads, err := c.server.deps.Attributor.HeadsAttributedTo(ctx, c.server.deps.Store.Pool, issueKey, c.answers, nil, nil)
	if err == nil && c.gateHeads != nil {
		heads, err = c.gateHeads.heads(ctx, c.server, issueKey, heads)
	}
>>>>>>> origin/legion/i19-e812
	if err == nil {
		c.issueHeads[issueKey] = heads
	}
	return heads, err
}

func (c *comparisonReader) readAttributedHeads(ctx context.Context, issue string) ([]delivery.AttributedHead, error) {
	q := store.Queryer(c.server.deps.Store.Pool)
	if !c.captureItemIdentities {
		return c.attributedHeadsOn(ctx, q, issue)
	}
	ctx, tx, viewer, err := c.server.beginItemRead(ctx)
	if err != nil {
		c.itemReadErr = err
		return nil, err
	}
	defer tx.Rollback(ctx)
	heads, err := c.attributedHeadsOn(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	capacity := len(heads)
	if c.at != noCommitNamed {
		capacity++
	}
	keys := make([]delivery.PullRequestKey, len(heads), capacity)
	for index, head := range heads {
		keys[index] = delivery.PullRequestKey{Repo: head.RowRepo(), Number: head.Number}
	}
	var newest resultItemNewest
	if c.at != noCommitNamed {
		var key delivery.PullRequestKey
		newest.head, key, newest.found, err = delivery.NewestPullRequestItemHead(ctx, tx, issue, c.answers)
		if err != nil {
			return nil, err
		}
		if newest.found {
			keys = append(keys, key)
		}
	}
	uses, err := c.server.readPullRequestItemUsesWithAnswers(ctx, tx, viewer, keys, c.answers)
	if err != nil {
		c.itemReadErr = err
		return nil, err
	}
	if c.at != noCommitNamed {
		if newest.found {
			use := uses[len(heads)]
			newest.hidden = use.Hidden || use.UnobservedKind
		}
		if c.itemNewest == nil {
			c.itemNewest = make(map[string]resultItemNewest)
		}
		c.itemNewest[issue] = newest
	}
	if c.itemHeads == nil {
		c.itemHeads = make(map[delivery.AttributedHead]bool, len(heads))
	}
	for index, head := range heads {
		hidden := uses[index].Hidden || uses[index].UnobservedKind
		c.itemHeads[head] = hidden
	}
	if c.needItemSubjects {
		subjects, err := checkStateSubjects(ctx, tx, heads)
		if err != nil {
			c.itemReadErr = err
			return nil, err
		}
		captured := resultItemSubjects{subjects: subjects, hidden: make(map[ciHeadKey]bool, len(subjects))}
		for _, subject := range subjects {
			key := ciHeadKeyOf(subject.repo, subject.head)
			for _, pull := range subject.pullRequests {
				for index, head := range heads {
					if pull.number == head.Number && strings.EqualFold(pull.rowRepo, head.RowRepo()) {
						captured.hidden[key] = captured.hidden[key] || uses[index].Hidden || uses[index].UnobservedKind
						break
					}
				}
			}
		}
		if c.itemSubjects == nil {
			c.itemSubjects = make(map[string]resultItemSubjects)
		}
		c.itemSubjects[issue] = captured
	}
	return heads, nil
}

func (c *comparisonReader) attributedHeadsOn(ctx context.Context, q store.Queryer, issue string) ([]delivery.AttributedHead, error) {
	heads, err := c.server.deps.Attributor.HeadsAttributedTo(ctx, q, issue, c.answers, nil, nil)
	if err == nil && c.gateHeads != nil {
		heads, err = c.gateHeads.headsOn(ctx, q, issue, heads)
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
	bases, subjects := pullRequestBases(heads, issueRepo, open, ordered)
	if c.captureItemIdentities {
		for index, head := range heads {
			c.rememberItemBasis(issueKey, check.When, head.Repo, bases[index], c.itemHeads[head])
		}
		for index := range subjects {
			subjects[index].itemHidden = c.itemBasisHidden(issueKey, check.When, subjects[index].repo, subjects[index].basis)
		}
	}
	if len(bases) == 0 {
		return c.noHeadBases(ctx, issueKey, unread)
	}
	return comparison{bases: bases, unread: unread, subjects: subjects, unordered: !ordered}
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
