package checkkit

import (
	"context"

	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	// other is whether the row names another repository than the issue's own that no read takes: the
	// issue's read crossed names, and the row would name the issue's own repository but does not carry
	// its GitHub id (branchCommitRepositoryOf).
	other bool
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
	if strings.EqualFold(linked, *own) {
		return ""
	}
	if heads, err := c.attributedHeads(ctx, issueKey); err == nil && ParentReadThroughOwn(heads, *own, linked) {
		return ""
	}
	return linked
}

// branchCommitRepositoryOf is commitRepositoryOf for a check read on a branch (after_merge,
// default_branch), whose bases are the merges of the issue's own repository as at, the issue's read
// of them, took them (mergeTargetOf). recordedID is GitHub's id of the repository the result's write
// decided, as GitHub answered for its name at the write (displaymodel.CheckResult.CommitRepoID), 0
// where the write did not learn it. Where the read crossed names, a name does not tell the issue's own
// repository from one that later took its old name, so the recorded id tells it: the row names the
// issue's own repository only where it carries at's id. A row that would name the issue's own
// repository by its name and does not carry at's id names another repository, which no read takes
// (other), and a row that names a linked repository is told as main tells it. Where the read did not
// cross names, the row is told as main tells it (commitRepositoryOf).
func (c *ComparisonReader) branchCommitRepositoryOf(ctx context.Context, issueKey string, commitRepo *string, recordedID int64, at mergeRepository) commitRepository {
	if !at.crossed {
		return c.commitRepositoryOf(ctx, issueKey, commitRepo)
	}
	if recordedID > 0 && recordedID == at.id {
		return commitRepository{}
	}
	owner := c.commitRepositoryOf(ctx, issueKey, commitRepo)
	owner.other = owner.linked == ""
	return owner
}

// branchRowRepository is rowRepository for a check read on a branch, with recordedID and at as in
// branchCommitRepositoryOf: the repository the row names, "" for the issue's own, where told is
// true, and told false where the row names a repository no read takes. Where the read did not cross
// names, it is rowRepository's name, as main reads it.
func (c *ComparisonReader) branchRowRepository(ctx context.Context, issueKey string, commitRepo *string, recordedID int64, at mergeRepository) (named string, told bool) {
	if !at.crossed {
		return c.rowRepository(ctx, issueKey, commitRepo), true
	}
	owner := c.branchCommitRepositoryOf(ctx, issueKey, commitRepo, recordedID, at)
	return owner.named, !owner.other
}

func ParentReadThroughOwn(heads []delivery.AttributedHead, own, repo string) bool {
	held := false
	for _, head := range heads {
		switch {
		case head.LinkedRepo != "" && strings.EqualFold(head.LinkedRepo, repo):
			return false
		case !strings.EqualFold(head.Repo, head.CommitRepo()) && strings.EqualFold(head.Repo, repo) && strings.EqualFold(head.CommitRepo(), own):
			held = true
		}
	}
	return held
}

// LinkedParentHeadRecorded is whether result, an ordinary result (neither derived from CI nor
// CI-absent), is recorded at head under the name the results writer gives it there: head is a
// pull request of a parent that the issue links (LinkedRepo, its own key) and whose head is another
// repository's commit (a fork's), and result names the link as its commit's repository
// (headRepositoryOther) at that head's commit. Main named such a head by the parent and counted the
// result there, so the results route (resultBasisAt), the check states settler (checkStatesPlacement)
// and the merge gate (commitStands) count it there too. Each reader's ci_repo still applies: a
// check whose ci_repo names the fork takes no such result. The issue must link the row and the
// result must name the parent's repository.
func LinkedParentHeadRecorded(head delivery.AttributedHead, result displaymodel.CheckResult) bool {
	return LinkedParentRecordedAt(head, head.HeadSHA, result)
}

// LinkedParentRecordedAt is LinkedParentHeadRecorded at sha, a head of head's pull request: its
// current head, or a former one the settler publishes (checkStatesPlacement.linkedParentFormerRecorded).
func LinkedParentRecordedAt(head delivery.AttributedHead, sha string, result displaymodel.CheckResult) bool {
	if head.LinkedRepo == "" || !strings.EqualFold(head.LinkedRepo, head.Repo) || strings.EqualFold(head.CommitRepo(), head.Repo) {
		return false
	}
	return sha == result.CommitSHA && result.CommitRepo != nil && strings.EqualFold(*result.CommitRepo, head.Repo) &&
		!result.CIAbsent && !strings.HasPrefix(result.ID, core.CiResultIDPrefix)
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
	walked := c.spelledOnce(repo)
	if check.When == CheckWhenAfterMerge {
		compared := c.repositoryBranchBases(ctx, check, walked, true)
		for index := range compared.bases {
			compared.bases[index].Repo = repo
		}
		c.linkedBases[key] = compared
		return compared
	}
	ownRepo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || ownRepo == nil {
		return noBases(model.ReasonReadFailed)
	}
	own := c.mergesIn(ctx, check.IssueKey, *ownRepo, false)
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed)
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
	c.linkedBases[key] = compared
	return compared
}

type linkedMergesAnswer struct {
	repos []string
	read  bool
}

func (c *ComparisonReader) linkedMergeCandidates(ctx context.Context, issueKey string) linkedMergesAnswer {
	if answer, held := c.linkedMerges[issueKey]; held {
		return answer
	}
	links, err := Of(c.server).LinkedRepositories(ctx, c.server.Deps.Store.Pool, issueKey)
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
