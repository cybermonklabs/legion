package api

import (
	"context"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// results_merge.go chooses the stored merge of an issue's work on each branch (mergeOn), and
// reads whether a result's commit holds it (holds). A missing merge time leaves a set unordered;
// a missing merge commit leaves that merge unknown. Where a GitHub refresh could answer, the
// reader owes it as missing and answers the row as it stands: a missing merge commit whatever rule
// last judged its row (mergeCommitOf), and a missing merge time only where a rule older than this
// build's last judged it, since a row the current rule judged has had GitHub's answer already
// (mergesOrdered). The delivery reconcile stores those answers and wakes each owing issue once one
// stands (delivery.OweComparisonReads).

// mergeLandings bounds the chain of pull requests followed from an integration branch to trunk.
const mergeLandings = 8

// mergeState is what a branch basis asks of a result's commit.
type mergeState int

const (
	// mergeNotAsked is unmerged default-branch work: every commit of that branch counts.
	mergeNotAsked mergeState = iota
	// mergeHeld requires the result's history to hold mergeAnswer.commit.
	mergeHeld
	// mergeAbsent is work known not to have reached this branch. No comparison is needed.
	mergeAbsent
	// mergeUnknown is a merge Dispatch cannot learn or order from the stored rows.
	mergeUnknown
)

type mergeAnswer struct {
	state  mergeState
	commit string
}

// mergesOrdered reports whether the stored merge times can order rows. A set of fewer than two
// rows needs no order and owes nothing. A row with no merge time leaves the set unordered, since
// the row ordered last may have merged last. The read owes a read of every such row a rule older
// than this build's last judged (delivery.AttributionRuleVersion, oweMerge), all in this one read
// rather than one row a reconcile pass, and the reconcile's read stamps each row at this build's
// rule. A row the current rule already judged and GitHub gave no time for
// (delivery.MarkPullRequestHeadChecked) is owed nothing, so no read asks GitHub again for an
// answer it already gave, and the row still leaves the set unordered.
func (c *comparisonReader) mergesOrdered(ctx context.Context, rows []delivery.MergeTime) bool {
	if len(rows) < 2 {
		return true
	}
	ordered := true
	for _, row := range rows {
		if row.MergedAt != nil {
			continue
		}
		ordered = false
		if row.AttributionRule < delivery.AttributionRuleVersion {
			c.oweMerge(ctx, row.Repo, row.Number)
		}
	}
	return ordered
}

// oweMerge owes a read, as missing, of a merged row that lacks its merge time or its merge commit
// (mergesOrdered, mergeCommitOf). A read at a named commit owes nothing (owe), so it stops before
// the read of the stored default branch. It owes nothing where that stored default branch says
// unreadable, as it does for every repository of a deployment with no App key
// (storedDefaultBranch), and it owes no read of that default branch.
func (c *comparisonReader) oweMerge(ctx context.Context, repo string, number int) {
	if c.at != noCommitNamed {
		return
	}
	if !c.storedDefaultBranch(ctx, repo).permitsOwe() {
		return
	}
	c.owe(delivery.OwedRead{Kind: delivery.OwedMergedPullRequest, Repo: repo, Number: number, Freshness: delivery.AnswerMissing})
}

// inMergeOrder reports whether pulls, already listed newest merge first by delivery
// (delivery.NewestMergeFirst), can be ordered by their stored times.
func (c *comparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	return c.mergesOrdered(ctx, times)
}

// mergeSet is the stored merges of one issue and repository, newest merge first. A failed store
// read and a set whose times cannot be ordered are not the absence of a merge.
type mergeSet struct {
	pulls   []delivery.MergedPullRequest
	read    bool
	ordered bool
}

func mergeRepoKey(repo string, linked bool) string {
	if !linked {
		return ""
	}
	return strings.ToLower(repo)
}

// mergesIn reads the issue's own attributed merges or the merges it links in another repository.
func (c *comparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if set, held := c.mergeSets[key]; held {
		return set
	}
	var pulls []delivery.MergedPullRequest
	var err error
	if linked {
		pulls, err = c.server.deps.Attributor.MergeIn(ctx, c.server.deps.Store.Pool, issueKey, repo)
	} else {
		pulls, err = c.server.deps.Attributor.MergeOfIssue(ctx, c.server.deps.Store.Pool, issueKey)
	}
	set := mergeSet{pulls: pulls, read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read the merges of a result's issue", "issue", issueKey, "repo", repo, "error", err)
	} else {
		set.ordered = c.inMergeOrder(ctx, pulls)
	}
	c.mergeSets[key] = set
	return set
}

// mergeOn follows the newest merge through at most mergeLandings stored landings to branch.
// Every branch and containment answer is read once per request.
func (c *comparisonReader) mergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	key := [3]string{issueKey, mergeRepoKey(repo, linked), branch}
	if answer, held := c.merges[key]; held {
		return answer
	}
	answer := c.readMergeOn(ctx, issueKey, repo, branch, linked)
	c.merges[key] = answer
	return answer
}

func (c *comparisonReader) readMergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	switch {
	case !set.read || !set.ordered:
		return mergeAnswer{state: mergeUnknown}
	case len(set.pulls) == 0:
		return mergeAnswer{state: mergeAbsent}
	}
	pull := set.pulls[0]
	for landed := 0; ; landed++ {
		merge, learned := c.mergeCommitOf(ctx, pull)
		switch {
		case !learned || pull.BaseRef == noMergedBranch:
			return mergeAnswer{state: mergeUnknown}
		case pull.BaseRef == branch:
			return mergeAnswer{state: mergeHeld, commit: merge}
		case landed == mergeLandings:
			return mergeAnswer{state: mergeAbsent}
		}
		var state mergeState
		if pull, state = c.landingOf(ctx, repo, pull.BaseRef, merge); state != mergeHeld {
			return mergeAnswer{state: state}
		}
	}
}

// landingOf is the newest stored landing whose final head holds merge. An unread containment
// answer or an unordered set leaves the landing unknown, since the newer row may be the one.
func (c *comparisonReader) landingOf(ctx context.Context, repo, branch, merge string) (delivery.MergedPullRequest, mergeState) {
	pulls, err := delivery.LandingOf(ctx, c.server.deps.Store.Pool, repo, branch)
	if err != nil {
		slog.Warn("dispatch: read the landing of a branch", "repo", repo, "branch", branch, "error", err)
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	if !c.inMergeOrder(ctx, pulls) {
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	for _, pull := range pulls {
		switch c.holds(ctx, repo, pull.HeadSHA, merge) {
		case delivery.Holds:
			return pull, mergeHeld
		case delivery.HoldUnknown:
			return delivery.MergedPullRequest{}, mergeUnknown
		}
	}
	return delivery.MergedPullRequest{}, mergeAbsent
}

// mergeCommitOf answers the row's merge commit, owing a refresh where the row names none.
func (c *comparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (string, bool) {
	if pull.MergeCommitSHA != "" {
		return pull.MergeCommitSHA, true
	}
	c.oweMerge(ctx, pull.Repo, pull.Number)
	return "", false
}

// holds answers the immutable stored containment fact. Equality needs no read. A missing fact
// owes a read, as missing, unless the stored repository is unreadable; a failed store read owes
// nothing. A stored fact never goes stale.
func (c *comparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	if commit == merge {
		return delivery.Holds
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	if answer, held := c.holdAnswers[key]; held {
		return answer
	}
	answer, err := delivery.ReadStoredCommitHolds(ctx, c.server.deps.Store.Pool, repo, commit, merge)
	if err != nil {
		slog.Warn("dispatch: read whether a commit holds a merge", "repo", repo, "commit", commit, "merge", merge, "error", err)
	} else if repository := c.storedDefaultBranch(ctx, repo); repository.permitsOwe() && answer == delivery.HoldUnknown {
		c.owe(delivery.OwedRead{Kind: delivery.OwedCommitHolds, Repo: repo, Ref: merge, SHA: commit, Freshness: delivery.AnswerMissing})
	}
	c.holdAnswers[key] = answer
	return answer
}
