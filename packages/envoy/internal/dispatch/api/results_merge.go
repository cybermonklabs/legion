package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	state      mergeState
	commit     string
	itemHidden bool
}

type mergeTimeFills struct {
	refreshed  map[mergeRow]refreshedMerge
	readOnly   bool
	answers    *delivery.HeadAnswers
	messages   *delivery.CommitMessageReads
	generation uint64
	items      *comparisonReader
}

type mergeRow struct {
	repo   string
	number int
}

type refreshedMerge struct {
	pull       delivery.MergedPullRequest
	found      bool
	itemHidden bool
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
	pull, found, err := s.readRefreshedItemMerge(ctx, fills, repo, number)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", "repo", repo, "number", number, "error", err)
	} else {
		learned = refreshedMerge{pull: pull, found: found}
		if fills.items != nil {
			learned.itemHidden = fills.items.itemMergeHidden(pull)
		}
	}
	if fills.refreshed == nil {
		fills.refreshed = map[mergeRow]refreshedMerge{}
	}
	fills.refreshed[key] = learned
	fills.generation++
	return learned
}

func (s *server) readRefreshedItemMerge(ctx context.Context, fills *mergeTimeFills, repo string, number int) (delivery.MergedPullRequest, bool, error) {
	if fills.items == nil {
		return delivery.MergedPullRequestOf(ctx, s.deps.Store.Pool, repo, number, *fills.answers)
	}
	pulls, err := fills.items.readItemMerges(ctx, func(ctx context.Context, q store.Queryer) ([]delivery.MergedPullRequest, error) {
		pull, found, err := delivery.MergedPullRequestOf(ctx, q, repo, number, *fills.answers)
		if err != nil || !found {
			return nil, err
		}
		return []delivery.MergedPullRequest{pull}, nil
	})
	if err != nil || len(pulls) == 0 {
		return delivery.MergedPullRequest{}, false, err
	}
	return pulls[0], true, nil
}

func (c *comparisonReader) rememberItemMerge(pull delivery.MergedPullRequest, hidden bool) {
	if !c.captureItemIdentities {
		return
	}
	if c.itemMerges == nil {
		c.itemMerges = make(map[delivery.MergedPullRequest]bool)
	}
	c.itemMerges[pull] = hidden
}

func (c *comparisonReader) itemMergeHidden(pull delivery.MergedPullRequest) bool {
	if !c.captureItemIdentities || pull.Number == 0 {
		return false
	}
	hidden, found := c.itemMerges[pull]
	if !found && c.itemReadErr == nil {
		c.itemReadErr = errors.New("result merge has no captured item decision")
	}
	return !found || hidden
}

func (c *comparisonReader) readItemMerges(ctx context.Context, read func(context.Context, store.Queryer) ([]delivery.MergedPullRequest, error)) ([]delivery.MergedPullRequest, error) {
	judged := func(ctx context.Context, q store.Queryer) ([]delivery.MergedPullRequest, error) {
		return c.facts.merges(ctx, q, func(q store.Queryer) ([]delivery.MergedPullRequest, error) { return read(ctx, q) })
	}
	if !c.captureItemIdentities {
		return judged(ctx, c.server.deps.Store.Pool)
	}
	ctx, tx, viewer, err := c.server.beginItemRead(ctx)
	if err != nil {
		c.itemReadErr = err
		return nil, err
	}
	defer tx.Rollback(ctx)
	pulls, err := judged(ctx, tx)
	if err != nil {
		return nil, err
	}
	keys := make([]delivery.PullRequestKey, len(pulls))
	for index, pull := range pulls {
		keys[index] = delivery.PullRequestKey{Repo: pull.Repo, Number: pull.Number}
	}
	uses, err := c.server.readPullRequestItemUsesWithAnswers(ctx, tx, viewer, keys, c.answers)
	if err != nil {
		c.itemReadErr = err
		return nil, err
	}
	for index, pull := range pulls {
		c.rememberItemMerge(pull, uses[index].Hidden || uses[index].UnobservedKind)
	}
	return pulls, nil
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
	if len(pulls) < 2 {
		return true
	}
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	if !c.server.fillMergeTimes(ctx, c.fills, times) {
		return false
	}
	for index := range pulls {
		hidden := c.itemMergeHidden(pulls[index])
		if refreshed, found := c.fills.refreshed[mergeRowOf(pulls[index].Repo, pulls[index].Number)]; found {
			hidden = hidden || refreshed.itemHidden
		}
		pulls[index].MergedAt = times[index].MergedAt
		c.rememberItemMerge(pulls[index], hidden)
	}
	slices.SortStableFunc(pulls, func(a, b delivery.MergedPullRequest) int { return newerMerge(a.MergeTime(), b.MergeTime()) })
	return true
}

type mergeSet struct {
	pulls []delivery.MergedPullRequest
	read  bool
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
	pulls, err := c.readItemMerges(ctx, func(ctx context.Context, q store.Queryer) ([]delivery.MergedPullRequest, error) {
		if linked {
			return c.server.deps.Attributor.MergeIn(ctx, q, issueKey, repo, c.answers)
		}
		return c.server.deps.Attributor.MergeOfIssue(ctx, q, issueKey, c.answers)
	})
	set := mergeSet{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read the merges of a result's issue", "issue", issueKey, "repo", repo, "error", err)
	} else {
		set.pulls = pulls
	}
	c.mergeSets[key] = set
	return set
}

type afterMergeSelection struct {
	branch      string
	merge       mergeAnswer
	unread      string
	storeFailed bool
}

func (c *comparisonReader) afterMergeIn(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if selection, ok := c.afterMerges[key]; ok {
		return selection
	}
	selection := c.selectAfterMerge(ctx, issueKey, repo, linked)
	c.afterMerges[key] = selection
	return selection
}

func (c *comparisonReader) selectAfterMerge(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: model.ReasonReadFailed, storeFailed: true}
	}
	absent := mergeAnswer{state: mergeAbsent}
	if len(set.pulls) == 0 {
		return afterMergeSelection{merge: absent}
	}
	branch, read := c.defaultBranchIn(ctx, repo)
	if branch == noDefaultBranchNamed {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: branchReadReason(read)}
	}
	return afterMergeSelection{branch: branch, merge: c.newestAfterMerge(ctx, repo, branch, set.pulls)}
}

type afterMergeStep struct {
	pull       delivery.MergedPullRequest
	depth      int
	itemHidden bool
}

func (c *comparisonReader) newestAfterMerge(ctx context.Context, repo, branch string, pulls []delivery.MergedPullRequest) mergeAnswer {
	unknown := mergeAnswer{state: mergeUnknown}
	var first [1]delivery.MergedPullRequest
	candidates := first[:0]
	var sideMerges []afterMergeStep
	var paths map[mergeRow]bool
	if c.captureItemIdentities {
		paths = make(map[mergeRow]bool, len(pulls))
	}
	for _, pull := range pulls {
		if !strings.EqualFold(pull.Repo, repo) {
			continue
		}
		hidden := c.itemMergeHidden(pull)
		pull, known := c.afterMergePullBase(ctx, pull)
		hidden = hidden || c.itemMergeHidden(pull)
		if !known {
			return unknown
		}
		if pull.BaseRef == branch {
			candidates = append(candidates, pull)
			if paths != nil {
				key := mergeRowOf(pull.Repo, pull.Number)
				previous, found := paths[key]
				paths[key] = hidden && (!found || previous)
			}
			continue
		}
		sideMerges = append(sideMerges, afterMergeStep{pull: pull, itemHidden: hidden})
	}
	if len(sideMerges) != 0 {
		var complete bool
		candidates, complete = c.afterMergeLandings(ctx, repo, branch, sideMerges, candidates, paths)
		if !complete {
			return unknown
		}
	}
	if len(candidates) == 0 {
		return mergeAnswer{state: mergeAbsent}
	}
	if !c.inMergeOrder(ctx, candidates) {
		return unknown
	}
	commit, learned, hidden := c.mergeCommitOf(ctx, candidates[0])
	if !learned {
		return unknown
	}
	return mergeAnswer{state: mergeHeld, commit: commit, itemHidden: hidden || paths[mergeRowOf(candidates[0].Repo, candidates[0].Number)]}
}

func (c *comparisonReader) afterMergePullBase(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.BaseRef != noMergedBranch {
		return pull, true
	}
	learned := c.server.refreshMerge(ctx, c.fills, pull.Repo, pull.Number)
	return learned.pull, learned.found && learned.pull.BaseRef != noMergedBranch
}

func (c *comparisonReader) afterMergeLandings(ctx context.Context, repo, branch string, queue []afterMergeStep, candidates []delivery.MergedPullRequest, paths map[mergeRow]bool) ([]delivery.MergedPullRequest, bool) {
	states := make(map[int]mergeState, len(queue)+len(candidates))
	for _, step := range queue {
		states[step.pull.Number] = mergeHeld
	}
	for _, pull := range candidates {
		states[pull.Number] = mergeHeld
	}
	for index := 0; index < len(queue); index++ {
		step := &queue[index]
		set := c.landingsFrom(ctx, repo, step.pull.BaseRef)
		if !set.read {
			return nil, false
		}
		depth := step.depth + 1
		var source string
		var sourceRead bool
		for _, landing := range set.pulls {
			if states[landing.Number] == mergeHeld ||
				depth == mergeLandings && landing.BaseRef != branch && landing.BaseRef != noMergedBranch {
				continue
			}
			if landing.MergedAt != nil && step.pull.MergedAt != nil && landing.MergedAt.Before(*step.pull.MergedAt) {
				continue
			}
			if !sourceRead {
				var hidden bool
				source, _, hidden = c.mergeCommitOf(ctx, step.pull)
				step.itemHidden = step.itemHidden || hidden
				sourceRead = true
			}
			if source == "" {
				states[landing.Number] = mergeUnknown
				continue
			}
			switch c.holds(ctx, repo, landing.HeadSHA, source) {
			case delivery.DoesNotHold:
				continue
			case delivery.HoldUnknown:
				states[landing.Number] = mergeUnknown
				continue
			}
			hidden := c.itemMergeHidden(landing)
			landing, known := c.afterMergePullBase(ctx, landing)
			hidden = hidden || c.itemMergeHidden(landing) || step.itemHidden
			if !known {
				return nil, false
			}
			states[landing.Number] = mergeHeld
			if landing.BaseRef == branch {
				candidates = append(candidates, landing)
				if paths != nil {
					key := mergeRowOf(landing.Repo, landing.Number)
					previous, found := paths[key]
					paths[key] = hidden && (!found || previous)
				}
			} else if depth < mergeLandings {
				queue = append(queue, afterMergeStep{pull: landing, depth: depth, itemHidden: hidden})
			}
		}
	}
	for _, state := range states {
		if state == mergeUnknown {
			return nil, false
		}
	}
	return candidates, true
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
	case !set.read || !c.inMergeOrder(ctx, set.pulls):
		return mergeAnswer{state: mergeUnknown}
	case len(set.pulls) == 0:
		return mergeAnswer{state: mergeAbsent}
	}
	pull, state, hidden := c.followMerge(ctx, repo, branch, set.pulls[0])
	return mergeAnswer{state: state, commit: pull.MergeCommitSHA, itemHidden: hidden}
}

func (c *comparisonReader) followMerge(ctx context.Context, repo, branch string, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState, bool) {
	hidden := c.itemMergeHidden(pull)
	for landed := 0; ; landed++ {
		merge, learned, mergeHidden := c.mergeCommitOf(ctx, pull)
		hidden = hidden || mergeHidden
		switch {
		case !learned || pull.BaseRef == noMergedBranch:
			return delivery.MergedPullRequest{}, mergeUnknown, hidden
		case pull.BaseRef == branch:
			pull.MergeCommitSHA = merge
			return pull, mergeHeld, hidden
		case landed == mergeLandings:
			return delivery.MergedPullRequest{}, mergeAbsent, hidden
		}
		var state mergeState
		if pull, state = c.landingOf(ctx, repo, pull.BaseRef, merge); state != mergeHeld {
			return delivery.MergedPullRequest{}, state, hidden
		}
		hidden = hidden || c.itemMergeHidden(pull)
	}
}

func (c *comparisonReader) landingOf(ctx context.Context, repo, branch, merge string) (delivery.MergedPullRequest, mergeState) {
	set := c.landingsFrom(ctx, repo, branch)
	pulls := set.pulls
	if !set.read || !c.inMergeOrder(ctx, pulls) {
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

func (c *comparisonReader) landingsFrom(ctx context.Context, repo, branch string) mergeSet {
	key := [2]string{strings.ToLower(repo), branch}
	if set, ok := c.landingSets[key]; ok {
		return set
	}
	pulls, err := c.readItemMerges(ctx, func(ctx context.Context, q store.Queryer) ([]delivery.MergedPullRequest, error) {
		return delivery.LandingOf(ctx, q, repo, branch, c.answers)
	})
	if err != nil {
		slog.Warn("dispatch: read the landing of a branch", "repo", repo, "branch", branch, "error", err)
	}
	set := mergeSet{pulls: pulls, read: err == nil}
	c.landingSets[key] = set
	return set
}

func (c *comparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (string, bool, bool) {
	hidden := c.itemMergeHidden(pull)
	if pull.MergeCommitSHA != "" {
		return pull.MergeCommitSHA, true, hidden
	}
	learned := c.server.refreshMerge(ctx, c.fills, pull.Repo, pull.Number)
	return learned.pull.MergeCommitSHA, learned.found && learned.pull.MergeCommitSHA != "", hidden || learned.itemHidden
}

func (c *comparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	if commit == merge {
		return delivery.Holds
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	if answer, memoized := c.holdAnswers[key]; memoized {
		return answer
	}
	answer, err := c.facts.commitHolds(ctx, c.server.deps.Store.Pool, repo, commit, merge)
	if err != nil {
		slog.Warn("dispatch: read whether a compared commit holds a merge", "repo", repo, "commit", commit, "merge", merge, "error", err)
	}
	if answer == delivery.HoldUnknown {
		answer = c.server.branches.CommitHolds(ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), repo, commit, merge, c.server.resultsNow(), c.readOnly)
	}
	c.holdAnswers[key] = answer
	return answer
}
