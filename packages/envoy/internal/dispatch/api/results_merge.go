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
	log        *slog.Logger
	generation uint64
}

type mergeRow struct {
	repo   string
	number int
}

type refreshedMerge struct {
	pull   delivery.MergedPullRequest
	found  bool
	causes []readCause
}

func (s *server) fillMergeTimes(ctx context.Context, fills *mergeTimeFills, rows []delivery.MergeTime) (ordered bool, causes []readCause) {
	if len(rows) < 2 {
		return true, nil
	}
	for index := range rows {
		row := &rows[index]
		if row.MergedAt != nil {
			continue
		}
		_, refreshed := fills.refreshed[mergeRowOf(row.Repo, row.Number)]
		if refreshed || row.AttributionRule < delivery.AttributionRuleVersion {
			learned := s.refreshMerge(ctx, fills, row.Repo, row.Number)
			if row.MergedAt = learned.pull.MergedAt; row.MergedAt != nil {
				continue
			}
			causes, refreshed = learned.causes, true
		}
		if len(causes) == 0 {
			err := errNoMergeTime
			if !refreshed {
				err = s.noMergeTime(ctx, fills, row.Repo, row.Number)
			}
			causes = []readCause{{key: causeKey{dependency: dependencyMergedPull, repo: row.Repo, number: row.Number}, err: err}}
		}
		return false, causes
	}
	return true, nil
}

func (s *server) noMergeTime(ctx context.Context, fills *mergeTimeFills, repo string, number int) error {
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.deps.Store.Pool, repo, number, *fills.answers)
	if err != nil {
		fills.logger().Warn("dispatch: read a merged pull request with no time of merge", "repo", repo, "number", number, "error", err)
	}
	if err != nil || !found {
		return errNoMergeTime
	}
	return earlierReadErr(errNoMergeTime, pull.Incomplete)
}

func mergeRowOf(repo string, number int) mergeRow {
	return mergeRow{repo: strings.ToLower(repo), number: number}
}

func (s *server) refreshMerge(ctx context.Context, fills *mergeTimeFills, repo string, number int) refreshedMerge {
	if learned, refreshed := fills.refreshed[mergeRowOf(repo, number)]; refreshed {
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
		fills.logger().Warn("dispatch: refresh a merged pull request a results read orders", "repo", repo, "number", number, "error", refreshErr)
	}
	learned := s.recordRefresh(ctx, fills, repo, number, refreshErr)
	fills.generation++
	return learned
}

func (s *server) recordRefresh(ctx context.Context, fills *mergeTimeFills, repo string, number int, readErr error) refreshedMerge {
	var learned refreshedMerge
	if readErr != nil {
		learned.causes = append(learned.causes, readCause{key: causeKey{dependency: dependencyPull, repo: repo, number: number}, err: readErr})
	}
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.deps.Store.Pool, repo, number, *fills.answers)
	if err != nil {
		fills.logger().Warn("dispatch: read a refreshed merged pull request", "repo", repo, "number", number, "error", err)
		learned.causes = append(learned.causes, readCause{key: causeKey{dependency: dependencyMergedPull, repo: repo, number: number}, err: err})
	} else {
		learned.pull, learned.found = pull, found
		if found && delivery.PullRequestRefused(readErr) {
			learned.causes[0].err = earlierReadErr(readErr, pull.Incomplete)
		}
	}
	if fills.refreshed == nil {
		fills.refreshed = map[mergeRow]refreshedMerge{}
	}
	fills.refreshed[mergeRowOf(repo, number)] = learned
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

func (f *mergeTimeFills) logger() *slog.Logger {
	if f.log == nil {
		return slog.Default()
	}
	return f.log
}

func (c *comparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	ordered, causes := c.server.fillMergeTimes(ctx, c.fills, times)
	if !ordered {
		c.met(causes...)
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
	causes  []readCause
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
		c.met(set.causes...)
		return set
	}
	var set mergeSet
	set.causes = c.capture(func() {
		var pulls []delivery.MergedPullRequest
		var err error
		merges := c.server.resultsReadOn(ctx, dependencyIssueMerges)
		if linked {
			pulls, err = c.server.deps.Attributor.MergeIn(merges, c.server.deps.Store.Pool, issueKey, repo, c.answers)
		} else {
			pulls, err = c.server.deps.Attributor.MergeOfIssue(merges, c.server.deps.Store.Pool, issueKey, c.answers)
		}
		unproven := c.at == noCommitNamed && slices.ContainsFunc(pulls, func(pull delivery.MergedPullRequest) bool { return !pull.Proven })
		set.read = err == nil && !unproven
		switch {
		case err != nil:
			c.log.Warn("dispatch: read the merges of a result's issue", "issue", issueKey, "repo", repo, "error", err)
			c.met(readCause{key: causeKey{dependency: dependencyIssueMerges, issue: issueKey, repo: repo}, err: err})
		case unproven:
			for _, pull := range pulls {
				if !pull.Proven {
					c.met(c.unprovenCause(pull.Repo, pull.Number, pull.Incomplete))
				}
			}
		default:
			set.pulls = pulls
			set.ordered = c.inMergeOrder(ctx, set.pulls)
		}
	})
	c.mergeSets[key] = set
	return set
}

func (c *comparisonReader) mergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	key := [3]string{issueKey, mergeRepoKey(repo, linked), branch}
	if answer, memoized := c.merges[key]; memoized {
		c.met(c.mergeCauses[key]...)
		return answer
	}
	var answer mergeAnswer
	causes := c.capture(func() { answer = c.readMergeOn(ctx, issueKey, repo, branch, linked) })
	c.merges[key], c.mergeCauses[key] = answer, causes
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
		case !learned:
			return mergeAnswer{state: mergeUnknown}
		case pull.BaseRef == noMergedBranch:
			c.met(readCause{key: causeKey{dependency: dependencyMergedPull, repo: pull.Repo, number: pull.Number}, err: errNoBaseBranch})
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
	pulls, err := delivery.LandingOf(c.server.resultsReadOn(ctx, dependencyLanding), c.server.deps.Store.Pool, repo, branch, c.answers)
	if err != nil {
		c.log.Warn("dispatch: read the landing of a branch", "repo", repo, "branch", branch, "error", err)
		c.met(readCause{key: causeKey{dependency: dependencyLanding, repo: repo, branch: branch}, err: err})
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
	if learned.found && learned.pull.MergeCommitSHA != "" {
		return learned.pull.MergeCommitSHA, true
	}
	if len(learned.causes) > 0 {
		c.met(learned.causes...)
	} else {
		c.met(readCause{key: causeKey{dependency: dependencyMergedPull, repo: pull.Repo, number: pull.Number}, err: errNoMergeCommit})
	}
	return "", false
}

func (c *comparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	if commit == merge {
		return delivery.Holds
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	held, memoized := c.holdAnswers[key]
	if !memoized {
		answer, err := c.server.branches.CommitHolds(ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), repo, commit, merge, c.server.resultsNow(), c.readOnly)
		held = heldAnswer[delivery.HoldAnswer]{answer: answer}
		if err != nil {
			held.cause = &readCause{key: causeKey{dependency: dependencyHolds, repo: repo, commit: commit, merge: merge}, err: err}
		}
		c.holdAnswers[key] = held
	}
	if held.cause != nil {
		c.met(*held.cause)
	}
	return held.answer
}
