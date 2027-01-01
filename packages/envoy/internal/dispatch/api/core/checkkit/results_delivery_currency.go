package checkkit

import (
	"cmp"
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// exactRecordedBases is the recorded non-default bases of pulls' merges that at's walk takes
// (mergedIn).
func exactRecordedBases(at mergeRepository, defaultBranch string, pulls []delivery.MergedPullRequest) []core.RecordedBase {
	var bases []core.RecordedBase
	for _, pull := range pulls {
		if landed, known := pull.LandedMerge(); known && mergedIn(landed, at) &&
			landed.BaseRef != noMergedBranch && landed.BaseRef != defaultBranch && landed.MergeCommitSHA != "" {
			bases = append(bases, core.RecordedBase{Branch: landed.BaseRef, Commit: landed.MergeCommitSHA, ExactOnly: true})
		}
	}
	return bases
}

type landingVisit struct {
	state         mergeState
	commit        string
	parents       []int
	unreadParents []int
}

func sourcesOfLanding(visits map[int]landingVisit, winner delivery.MergedPullRequest, candidates []delivery.MergedPullRequest, originals []afterMergeStep) []core.RecordedBase {
	if len(visits) == 0 {
		return nil
	}
	type sourceStep struct {
		number    int
		exactOnly bool
	}
	var pending []sourceStep
	seen := make(map[int]bool)
	add := func(number int, exactOnly bool) {
		if prior, held := seen[number]; held && (!prior || exactOnly) {
			return
		}
		seen[number] = exactOnly
		pending = append(pending, sourceStep{number: number, exactOnly: exactOnly})
	}
	add(winner.Number, false)
	for _, candidate := range candidates {
		if landed, known := candidate.LandedMerge(); known && landed.Number == winner.Number && strings.EqualFold(landed.Repo, winner.Repo) {
			add(candidate.Number, false)
		}
	}
	for depth := 0; depth < mergeLandings && len(pending) > 0; depth++ {
		level := len(pending)
		for _, step := range pending[:level] {
			visit := visits[step.number]
			for _, parent := range visit.parents {
				add(parent, step.exactOnly)
			}
			for _, parent := range visit.unreadParents {
				add(parent, true)
			}
		}
		pending = pending[level:]
	}
	var sources []core.RecordedBase
	for _, step := range originals {
		commit := visits[step.pull.Number].commit
		if exactOnly, held := seen[step.pull.Number]; held && (!exactOnly || commit != "") {
			sources = append(sources, core.RecordedBase{Branch: step.pull.BaseRef, Commit: commit, ExactOnly: exactOnly})
		}
	}
	return sources
}

func (c *ComparisonReader) placeAfterMergeResults(ctx context.Context, check *displaymodel.CheckBlock) {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid || check.Repo == "" {
		return
	}
	for i := range check.Results {
		result := &check.Results[i]
		if result.CommitStands.Answer == model.CommitAtBasis {
			continue
		}
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		repo := check.Repo
		if owner.linked != "" {
			repo = owner.linked
		}
		if scope != "" && !strings.EqualFold(scope, repo) {
			continue
		}
		key := [2]string{check.IssueKey, mergeRepoKey(repo, owner.linked != "")}
		selection := c.afterMerges[key]
		if len(selection.recorded) == 0 {
			continue
		}
		*result.CommitStands = c.onRecordedBase(ctx, check.IssueKey, repo, owner.named, result.CommitSHA, selection, *result.CommitStands)
	}
}

func (c *ComparisonReader) onRecordedBase(ctx context.Context, issue, repo, named, commit string, selection afterMergeSelection, answer model.ResultCommitStands) model.ResultCommitStands {
	for _, base := range selection.recorded {
		if commit != "" && commit == base.Commit {
			return core.AtRecordedBase(named, base.Branch, commit)
		}
	}
	if c.discoveryFailedFor(issue, strings.ToLower(repo)) {
		return answer
	}
	// GitHub is asked under the name the read walked (afterMergeSelection.renamed).
	walked := cmp.Or(selection.renamed, repo)
	unknown := model.ResultCommitStands{Answer: model.CommitUnknown, Repo: named, Reason: model.ReasonReadFailed}
	for _, base := range selection.recorded {
		if base.ExactOnly {
			continue
		}
		branch := base.Branch
		membership := c.onRecordedBranch(ctx, walked, branch, commit, selection.branch)
		if membership != delivery.BranchCarries && selection.merge.state == mergeAbsent {
			fallback := c.onBranch(ctx, walked, selection.branch, commit)
			if fallback == delivery.BranchCarries || membership == delivery.BranchDoesNotCarry {
				branch, membership = selection.branch, fallback
			}
		}
		if membership == delivery.BranchDoesNotCarry {
			continue
		}
		if membership != delivery.BranchCarries || base.Commit == "" {
			answer = unknown
			continue
		}
		switch c.holds(ctx, walked, commit, base.Commit) {
		case delivery.Holds:
			return core.AtRecordedBase(named, branch, base.Commit)
		case delivery.HoldUnknown:
			answer = unknown
		}
	}
	return answer
}

func (c *ComparisonReader) onRecordedBranch(ctx context.Context, repo, branch, commit, defaultBranch string) delivery.BranchAnswer {
	answer := c.onBranch(ctx, repo, branch, commit)
	if answer != delivery.BranchCarries || !c.Commits[[3]string{repo, branch, commit}].Stored.ReusedMembership() {
		return answer
	}
	key := [2]string{strings.ToLower(repo), branch}
	head, found := c.recordedBranches[key]
	if !found {
		sha, err := delivery.RepositoryBranchHead(ctx, c.server.Deps.ResultsGitHubForAPI(), repo, branch, defaultBranch)
		head = core.RecordedBranchHead{Commit: sha, Read: err == nil}
		if c.recordedBranches == nil {
			c.recordedBranches = make(map[[2]string]core.RecordedBranchHead)
		}
		c.recordedBranches[key] = head
	}
	if !head.Read {
		return delivery.BranchUnknown
	}
	if head.Commit == "" {
		return delivery.BranchDoesNotCarry
	}
	// A stored positive can outlive a reset of the branch.
	switch c.holds(ctx, repo, head.Commit, commit) {
	case delivery.Holds:
		return delivery.BranchCarries
	case delivery.DoesNotHold:
		return delivery.BranchDoesNotCarry
	default:
		return delivery.BranchUnknown
	}
}
