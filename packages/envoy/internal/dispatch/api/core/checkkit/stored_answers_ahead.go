package checkkit

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// storedAnswersAhead lets a read take what the store holds of every result's commit and wording in
// a fixed number of statements, where readsAhead asks for that, and not in some for each of them.
// storedHeads are the stored heads of the results' commits. A read of GitHub can store or lay the
// heads of a later commit, so each one forgets them.
type storedAnswersAhead struct {
	readsAhead  bool
	storedHeads map[[3]string]delivery.StoredHeads
}

// headsAhead follows readAnsweredElsewhere: another process stores the heads of a commit before it
// records that the commit is answered.
func (c *ComparisonReader) headsAhead(ctx context.Context, checks []displaymodel.CheckBlock) {
	if !c.readsAhead {
		return
	}
	asked := map[[3]string]struct{}{}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		for _, result := range check.Results {
			if repo, read := c.readThroughRepository(ctx, result); read == delivery.RepositoryReadable {
				asked[[3]string{repo, result.CommitSHA, result.CheckIssueKey}] = struct{}{}
			}
		}
	}
	if len(asked) == 0 {
		return
	}
	stored, err := delivery.HeadsStoredAt(ctx, c.server.Deps.Store.Pool, slices.Collect(maps.Keys(asked)), c.Answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of the results' commits", apirefusal.LogFields(err)...)
		return
	}
	c.storedHeads = stored
}

func (c *ComparisonReader) headsStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	if heads, ahead := c.storedHeads[[3]string{repo, sha, issueKey}]; ahead {
		return heads.Stored, heads.Unattributed, nil
	}
	return delivery.HeadStoredAt(c.server.Hooks.BeforeStoredHeadsRead(ctx, repo, sha), c.server.Deps.Store.Pool, repo, sha, issueKey, c.Answers)
}

func (c *ComparisonReader) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	stored, unattributed, err = c.headsStoredAt(ctx, repo, sha, issueKey)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
	return stored, unattributed, err
}

// wordsAhead reads the recorded words of each check of document that has a result of other words.
func (c *ComparisonReader) wordsAhead(ctx context.Context, document string, checks []displaymodel.CheckBlock) error {
	if !c.readsAhead {
		return nil
	}
	var blocks []string
	var versions []int32
	asked := map[checkWordsKey]bool{}
	add := func(block string, version int) {
		if key := (checkWordsKey{document, block, version}); version > 0 && !asked[key] {
			asked[key] = true
			blocks, versions = append(blocks, block), append(versions, int32(version))
		}
	}
	for _, check := range checks {
		for _, result := range check.Results {
			if result.CheckVersion != check.Version && result.CheckSHA256 != check.SHA256 {
				add(check.BlockID, check.Version)
				add(check.BlockID, result.CheckVersion)
			}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	return c.words.readAhead(ctx, c.server.Deps.Store.Pool, document, blocks, versions)
}

// commitsAhead is what to read of the store before the results are placed one by one: of each
// {repository, branch, commit} of places whether the branch carries the commit, and of each
// {repository, commit, merge} of pairs whether the commit holds the merge.
type commitsAhead struct {
	places, pairs map[[3]string]struct{}
}

func (ahead *commitsAhead) add(repo, branch, commit, merge string) {
	if ahead.places == nil {
		ahead.places, ahead.pairs = map[[3]string]struct{}{}, map[[3]string]struct{}{}
	}
	ahead.places[[3]string{repo, branch, commit}] = struct{}{}
	if merge != "" {
		ahead.pairs[[3]string{strings.ToLower(repo), commit, merge}] = struct{}{}
	}
}

// branchesAhead reads, for each check compared with a branch, whether the branch carries the commits
// that it has results at and whether these hold the merge, as onNamedBranch asks of them.
func (c *ComparisonReader) branchesAhead(ctx context.Context, checks []displaymodel.CheckBlock) {
	if !c.readsAhead || c.at != NoCommitNamed {
		return
	}
	var ahead commitsAhead
	for _, check := range checks {
		if check.When == docs.CheckWhenBeforeMerge || len(check.Results) == 0 {
			continue
		}
		own, answered := c.RepositoryOf(ctx, check.IssueKey)
		compared := c.comparedWith(ctx, check)
		if !answered || own == nil || compared.reason != "" || compared.mergeUnread != "" {
			continue
		}
		for _, result := range check.Results {
			repo, on := compared.at.asked(*own), compared
			owner := c.branchCommitRepositoryOf(ctx, check.IssueKey, result.CommitRepo, result.CommitRepoID, compared.at)
			if owner.other {
				continue
			}
			if owner.linked != "" {
				repo, on = owner.linked, c.linkedBranchBases(ctx, check, owner.linked)
			}
			if len(on.bases) == 0 {
				continue
			}
			merge := ""
			if on.branchMerge.state == mergeHeld {
				merge = on.branchMerge.commit
			}
			ahead.add(repo, on.bases[0].Branch, result.CommitSHA, merge)
		}
	}
	c.readCommitsAhead(ctx, ahead)
}

// recordedBasesAhead reads what onRecordedBase asks of each result after a merge, at the branches
// that the issue's pull requests merged into.
func (c *ComparisonReader) recordedBasesAhead(ctx context.Context, checks []displaymodel.CheckBlock) {
	if !c.readsAhead {
		return
	}
	var ahead commitsAhead
	for _, check := range checks {
		if check.When != CheckWhenAfterMerge || check.Repo == "" {
			continue
		}
		own := c.afterMerges[[2]string{check.IssueKey, mergeRepoKey(check.Repo, false)}]
		for _, result := range check.Results {
			owner := c.branchCommitRepositoryOf(ctx, check.IssueKey, result.CommitRepo, result.CommitRepoID, own.at)
			if owner.other || result.CommitStands.Answer == model.CommitAtBasis {
				continue
			}
			repo := check.Repo
			if owner.linked != "" {
				repo = owner.linked
			}
			selection := c.afterMerges[[2]string{check.IssueKey, mergeRepoKey(repo, owner.linked != "")}]
			walked := selection.at.asked(repo)
			for _, base := range selection.recorded {
				if base.ExactOnly {
					continue
				}
				ahead.add(walked, base.Branch, result.CommitSHA, base.Commit)
				if selection.merge.state == mergeAbsent {
					ahead.add(walked, selection.branch, result.CommitSHA, "")
				}
			}
		}
	}
	c.readCommitsAhead(ctx, ahead)
}

func (c *ComparisonReader) readCommitsAhead(ctx context.Context, ahead commitsAhead) {
	maps.DeleteFunc(ahead.places, func(place [3]string, _ struct{}) bool { _, held := c.Commits[place]; return held })
	maps.DeleteFunc(ahead.pairs, func(pair [3]string, _ struct{}) bool { _, held := c.HoldAnswers[pair]; return held })
	pool := c.server.Deps.Store.Pool
	if len(ahead.places) != 0 {
		standing, err := delivery.StandingBranchCommits(ctx, pool, slices.Collect(maps.Keys(ahead.places)), c.Answers, Of(c.server).ResultsNow())
		if err != nil {
			slog.Warn("dispatch: read the stored branches of the results' commits", apirefusal.LogFields(err)...)
		}
		for place, commit := range standing {
			c.Commits[place] = core.ComparedBranchCommit{Answer: commit.Answer, Stored: commit.Stored}
		}
	}
	if len(ahead.pairs) != 0 {
		stored, err := delivery.StoredHolds(ctx, pool, slices.Collect(maps.Keys(ahead.pairs)))
		if err != nil {
			slog.Warn("dispatch: read which of the results' commits hold the merge", apirefusal.LogFields(err)...)
		}
		for pair, answer := range stored {
			c.HoldAnswers[pair] = core.HoldRead{Answer: answer}
		}
	}
}
