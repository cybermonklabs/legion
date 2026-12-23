package api

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const mergeLandings = 8

type mergeState int

const (
	mergeNotAsked mergeState = iota
	mergeHeld
	mergeAbsent
	mergeUnknown
)

type mergeAnswer struct {
	state  mergeState
	commit string
}

type mergeTimeFills struct {
	refreshed  map[mergeRow]refreshedMerge
	readOnly   bool
	answers    *delivery.HeadAnswers
	messages   *delivery.CommitMessageReads
	generation uint64
}

type mergeRow struct {
	repo   string
	number int
}

type refreshedMerge struct {
	pull  delivery.MergedPullRequest
	found bool
}

func (s *server) fillMergeTimes(ctx context.Context, fills *mergeTimeFills, rows []delivery.MergeTime) (ordered bool) {
	if len(rows) < 2 {
		return true
	}
	for index := range rows {
		row := &rows[index]
		if row.MergedAt == nil {
			if _, refreshed := fills.refreshed[mergeRowOf(row.Repo, row.Number)]; refreshed || row.AttributionRule < delivery.AttributionRuleVersion {
				row.MergedAt = s.refreshMerge(ctx, fills, row.Repo, row.Number).pull.MergedAt
			}
		}
		if row.MergedAt == nil {
			return false
		}
	}
	return true
}

func mergeRowOf(repo string, number int) mergeRow {
	return mergeRow{repo: strings.ToLower(repo), number: number}
}

func (s *server) refreshMerge(ctx context.Context, fills *mergeTimeFills, repo string, number int) refreshedMerge {
	key := mergeRowOf(repo, number)
	if learned, refreshed := fills.refreshed[key]; refreshed {
		return learned
	}
	var refreshErr error
	if fills.readOnly {
		pulls, err := s.deps.Attributor.ReadPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), fills.messages, repo, number, s.resultsNow(), *fills.answers)
		fills.answers.Add(pulls)
		refreshErr = err
	} else {
		refreshErr = s.deps.Attributor.RefreshPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), s.deps.Events, fills.messages, repo, number, s.resultsNow())
	}
	if refreshErr != nil {
		slog.Warn("dispatch: refresh a merged pull request a results read orders", "repo", repo, "number", number, "error", refreshErr)
	}
	var learned refreshedMerge
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.deps.Store.Pool, repo, number, *fills.answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", "repo", repo, "number", number, "error", err)
	} else {
		learned = refreshedMerge{pull: pull, found: found}
	}
	if fills.refreshed == nil {
		fills.refreshed = map[mergeRow]refreshedMerge{}
	}
	fills.refreshed[key] = learned
	fills.generation++
	return learned
}

func newerMerge(a, b delivery.MergeTime) int {
	switch {
	case a.MergedAt != nil && b.MergedAt != nil && !a.MergedAt.Equal(*b.MergedAt):
		return b.MergedAt.Compare(*a.MergedAt)
	case a.MergedAt != nil && b.MergedAt == nil:
		return -1
	case a.MergedAt == nil && b.MergedAt != nil:
		return 1
	}
	return b.Number - a.Number
}

func (c *comparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	if !c.server.fillMergeTimes(ctx, c.fills, times) {
		return false
	}
	for index := range pulls {
		pulls[index].MergedAt = times[index].MergedAt
	}
	slices.SortStableFunc(pulls, func(a, b delivery.MergedPullRequest) int { return newerMerge(a.MergeTime(), b.MergeTime()) })
	return true
}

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

func (c *comparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if set, memoized := c.mergeSets[key]; memoized {
		return set
	}
	var pulls []delivery.MergedPullRequest
	var err error
	if linked {
		pulls, err = c.server.deps.Attributor.MergeIn(ctx, c.server.deps.Store.Pool, issueKey, repo, c.answers)
	} else {
		pulls, err = c.server.deps.Attributor.MergeOfIssue(ctx, c.server.deps.Store.Pool, issueKey, c.answers)
	}
	set := mergeSet{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read the merges of a result's issue", "issue", issueKey, "repo", repo, "error", err)
	} else {
		set.pulls = pulls
		set.ordered = c.inMergeOrder(ctx, set.pulls)
	}
	c.mergeSets[key] = set
	return set
}

func (c *comparisonReader) mergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	key := [3]string{issueKey, mergeRepoKey(repo, linked), branch}
	if answer, memoized := c.merges[key]; memoized {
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

func (c *comparisonReader) landingOf(ctx context.Context, repo, branch, merge string) (delivery.MergedPullRequest, mergeState) {
	pulls, err := delivery.LandingOf(ctx, c.server.deps.Store.Pool, repo, branch, c.answers)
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

func (c *comparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (string, bool) {
	if pull.MergeCommitSHA != "" {
		return pull.MergeCommitSHA, true
	}
	learned := c.server.refreshMerge(ctx, c.fills, pull.Repo, pull.Number)
	return learned.pull.MergeCommitSHA, learned.found && learned.pull.MergeCommitSHA != ""
}

func (c *comparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	if commit == merge {
		return delivery.Holds
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	if answer, memoized := c.holdAnswers[key]; memoized {
		return answer
	}
	answer := c.server.branches.CommitHolds(ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), repo, commit, merge, c.server.resultsNow(), c.readOnly)
	c.holdAnswers[key] = answer
	return answer
}
