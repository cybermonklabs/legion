package checkkit

import (
	"context"

	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// to. The record route takes such a commit (refuseUnknownCommit) and keeps the repository with

func JoinAnd(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

type LinkedRepository struct {
	Repo    string `json:"-" dispatch:"private"`
	Numbers []int  `json:"-" dispatch:"private"`
}

func (s *Server) LinkedRepositories(ctx context.Context, q store.Queryer, issueKey string) ([]LinkedRepository, error) {
	pulls, err := s.Deps.Attributor.LinkedPullRequests(ctx, q, issueKey)
	if err != nil {
		return nil, err
	}
	var linked []LinkedRepository
	for _, pull := range pulls {
		at := slices.IndexFunc(linked, func(l LinkedRepository) bool { return strings.EqualFold(l.Repo, pull.Repo) })
		if at < 0 {
			linked = append(linked, LinkedRepository{Repo: pull.Repo})
			at = len(linked) - 1
		}
		linked[at].Numbers = append(linked[at].Numbers, pull.Number)
	}
	return linked, nil
}

type commitRepository struct {
	linked string
	named  string
	read   delivery.RepositoryRead
}

// a repository GitHub said holds the commit when the result was recorded (refuseUnknownCommit).
func (c *ComparisonReader) commitRepositoryOf(ctx context.Context, issueKey string, commitRepo *string) commitRepository {
	named := c.rowRepository(ctx, issueKey, commitRepo)
	owner := commitRepository{linked: c.spelledOnce(named), named: named}
	if owner.linked != "" {
		_, owner.read = c.defaultBranchIn(ctx, owner.linked)
	}
	return owner
}

func (c *ComparisonReader) commitRepositoryName(ctx context.Context, issueKey string, commitRepo *string) string {
	return c.spelledOnce(c.rowRepository(ctx, issueKey, commitRepo))
}

func (c *ComparisonReader) rowRepository(ctx context.Context, issueKey string, commitRepo *string) string {
	if commitRepo == nil {
		return ""
	}
	linked := *commitRepo
	own, answered := c.RepositoryOf(ctx, issueKey)
	if !answered || own == nil {
		return linked
	}
	ownRow := strings.EqualFold(linked, *own)
	if !ownRow {
		heads, err := c.AttributedHeads(ctx, issueKey)
		ownRow = err == nil && ParentReadThroughOwn(heads, *own, linked)
	}
	if ownRow {
		return ""
	}
	return linked
}

func ParentReadThroughOwn(heads []delivery.AttributedHead, own, repo string) bool {
	held := false
	for _, head := range heads {
		switch {
		case head.LinkedRepo != "" && strings.EqualFold(head.LinkedRepo, repo):
			return false
		case head.PullRepo != "" && strings.EqualFold(head.PullRepo, repo) && strings.EqualFold(head.Repo, own):
			held = true
		}
	}
	return held
}

func (c *ComparisonReader) spelledOnce(repo string) string {
	if repo == "" {
		return ""
	}
	key := strings.ToLower(repo)
	if spelled, met := c.spellings[key]; met {
		return spelled
	}
	c.spellings[key] = repo
	return repo
}

func (c *ComparisonReader) linkedBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string) comparison {
	key := [3]string{check.IssueKey, check.When, strings.ToLower(repo)}
	if compared, held := c.linkedBases[key]; held {
		return compared
	}
	compared, cache := c.computeLinkedBranchBases(ctx, check, repo)
	if cache {
		c.linkedBases[key] = compared
	}
	return compared
}

func (c *ComparisonReader) computeLinkedBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string) (comparison, bool) {
	walked := c.spelledOnce(repo)
	if check.When == CheckWhenAfterMerge {
		compared := c.repositoryBranchBases(ctx, check, walked, true)
		for index := range compared.bases {
			compared.bases[index].Repo = repo
		}
		return compared, true
	}
	ownRepo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || ownRepo == nil {
		return noBases(model.ReasonReadFailed), false
	}
	own := c.mergesIn(ctx, check.IssueKey, *ownRepo, false)
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed), false
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, "")
	compared := c.branchesIn(ctx, check, walked, true, merged)
	for index := range compared.bases {
		compared.bases[index].Repo = repo
	}
	if len(compared.bases) == 0 && compared.reason == "" {
		reason := model.ReasonRepositoryUnreadable
		if _, read := c.defaultBranchIn(ctx, walked); read != delivery.RepositoryReadable {
			reason = branchReadReason(read)
		}
		compared = noBases(reason)
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared, true
}

type linkedMergesAnswer struct {
	repos []string
	read  bool
}

func (c *ComparisonReader) linkedMergeCandidates(ctx context.Context, issueKey string) linkedMergesAnswer {
	if answer, held := c.linkedMerges[issueKey]; held {
		return answer
	}
	links, err := c.facts.LinkedRepositories(ctx, issueKey)
	answer := linkedMergesAnswer{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read linked repositories for merged work", append([]any{"issue", issueKey}, apirefusal.LogFields(err)...)...)
	}
	for _, link := range links {
		set := c.mergesIn(ctx, issueKey, link.Repo, true)
		answer.read = answer.read && set.read
		if len(set.pulls) > 0 {
			answer.repos = append(answer.repos, link.Repo)
		}
	}
	c.linkedMerges[issueKey] = answer
	return answer
}
