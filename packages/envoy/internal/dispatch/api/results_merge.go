package api

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		pulls[index].MergedAt = times[index].MergedAt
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
	}
	c.mergeSets[key] = set
	return set
}

type afterMergeSelection struct {
	branch      string
	merge       mergeAnswer
	recorded    []recordedBase
	unread      string
	storeFailed bool
}

type recordedBase struct {
	branch, commit string
	exactOnly      bool
}

func (c *comparisonReader) afterMergeIn(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if selection, ok := c.afterMerges[key]; ok {
		return selection
	}
	set := c.mergesIn(ctx, issueKey, repo, linked)
	selection := c.selectAfterMerge(ctx, repo, set)
	if c.resultBases && selection.branch != noDefaultBranchNamed && selection.merge.state == mergeUnknown {
		// A failed delivery read does not erase the exact commits already recorded on their bases.
		for _, pull := range set.pulls {
			if !strings.EqualFold(pull.Repo, repo) || pull.BaseRef == noMergedBranch ||
				pull.BaseRef == selection.branch || pull.MergeCommitSHA == "" {
				continue
			}
			selection.recorded = append(selection.recorded, recordedBase{
				branch: pull.BaseRef, commit: pull.MergeCommitSHA, exactOnly: true,
			})
		}
	}
	c.afterMerges[key] = selection
	return selection
}

func (c *comparisonReader) selectAfterMerge(ctx context.Context, repo string, set mergeSet) afterMergeSelection {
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
	return c.newestAfterMerge(ctx, repo, branch, set.pulls)
}

type afterMergeStep struct {
	pull  delivery.MergedPullRequest
	depth int
}

func (c *comparisonReader) newestAfterMerge(ctx context.Context, repo, branch string, pulls []delivery.MergedPullRequest) afterMergeSelection {
	unknown := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeUnknown}}
	var first [1]delivery.MergedPullRequest
	candidates := first[:0]
	var sideMerges []afterMergeStep
	for _, pull := range pulls {
		if !strings.EqualFold(pull.Repo, repo) {
			continue
		}
		pull, known := c.afterMergePullBase(ctx, pull)
		if !known {
			return unknown
		}
		if pull.BaseRef == branch {
			candidates = append(candidates, pull)
			continue
		}
		sideMerges = append(sideMerges, afterMergeStep{pull: pull})
	}
	var visits map[int]landingVisit
	if len(sideMerges) != 0 {
		candidates, visits = c.afterMergeLandings(ctx, repo, branch, sideMerges, candidates)
		if visits == nil {
			return unknown
		}
	}
	if len(candidates) == 0 {
		selection := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeAbsent}}
		if c.resultBases && len(sideMerges) != 0 {
			pull := sideMerges[0].pull
			selection.recorded = []recordedBase{{branch: pull.BaseRef}}
			if len(sideMerges) == 1 || sideMerges[len(sideMerges)-1].pull.MergedAt != nil {
				selection.recorded[0].commit, _ = c.mergeCommitOf(ctx, pull)
			}
		}
		return selection
	}
	if !c.inMergeOrder(ctx, candidates) {
		return unknown
	}
	commit, learned := c.mergeCommitOf(ctx, candidates[0])
	if !learned {
		return unknown
	}
	return afterMergeSelection{
		branch: branch, merge: mergeAnswer{state: mergeHeld, commit: commit},
		recorded: sourcesOfLanding(visits, candidates[0].Number, sideMerges),
	}
}

func (c *comparisonReader) afterMergePullBase(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.BaseRef != noMergedBranch {
		return pull, true
	}
	learned := c.server.refreshMerge(ctx, c.fills, pull.Repo, pull.Number)
	return learned.pull, learned.found && learned.pull.BaseRef != noMergedBranch
}

type landingVisit struct {
	state         mergeState
	commit        string
	parents       []int
	unreadParents []int
	included      bool
	unreadSource  bool
}

func sourcesOfLanding(visits map[int]landingVisit, landing int, originals []afterMergeStep) []recordedBase {
	if len(visits[landing].parents) == 0 && len(visits[landing].unreadParents) == 0 {
		return nil
	}
	type sourceStep struct {
		number    int
		exactOnly bool
	}
	pending := []sourceStep{{number: landing}}
	add := func(number int, exactOnly bool) {
		visit := visits[number]
		if visit.included || (exactOnly && visit.unreadSource) {
			return
		}
		if exactOnly {
			visit.unreadSource = true
		} else {
			visit.included = true
		}
		visits[number] = visit
		pending = append(pending, sourceStep{number: number, exactOnly: exactOnly})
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
	var sources []recordedBase
	for _, step := range originals {
		if visit := visits[step.pull.Number]; visit.included || visit.unreadSource && visit.commit != "" {
			sources = append(sources, recordedBase{branch: step.pull.BaseRef, commit: visit.commit, exactOnly: !visit.included})
		}
	}
	return sources
}

func (c *comparisonReader) afterMergeLandings(ctx context.Context, repo, branch string, queue []afterMergeStep, candidates []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, map[int]landingVisit) {
	visits := make(map[int]landingVisit, len(queue)+len(candidates))
	for _, step := range queue {
		visits[step.pull.Number] = landingVisit{state: mergeHeld}
	}
	for _, pull := range candidates {
		visits[pull.Number] = landingVisit{state: mergeHeld}
	}
	for index := 0; index < len(queue); index++ {
		step := &queue[index]
		set := c.landingsFrom(ctx, repo, step.pull.BaseRef)
		if !set.read {
			return candidates, nil
		}
		depth := step.depth + 1
		var source string
		var sourceRead bool
		for _, landing := range set.pulls {
			visit := visits[landing.Number]
			if landing.Number == step.pull.Number || visit.state == mergeHeld && !c.resultBases ||
				depth == mergeLandings && landing.BaseRef != branch && landing.BaseRef != noMergedBranch {
				continue
			}
			if landing.MergedAt != nil && step.pull.MergedAt != nil && landing.MergedAt.Before(*step.pull.MergedAt) {
				continue
			}
			if !sourceRead {
				source, _ = c.mergeCommitOf(ctx, step.pull)
				original := visits[step.pull.Number]
				original.commit = source
				visits[step.pull.Number] = original
				sourceRead = true
			}
			held := delivery.HoldUnknown
			if source != "" {
				held = c.holds(ctx, repo, landing.HeadSHA, source)
			}
			switch held {
			case delivery.DoesNotHold:
				continue
			case delivery.HoldUnknown:
				if c.resultBases {
					visit.unreadParents = append(visit.unreadParents, step.pull.Number)
				}
				if visit.state != mergeHeld {
					visit.state = mergeUnknown
				}
				visits[landing.Number] = visit
				continue
			}
			if c.resultBases {
				visit.parents = append(visit.parents, step.pull.Number)
			}
			if visit.state == mergeHeld {
				visits[landing.Number] = visit
				continue
			}
			landing, known := c.afterMergePullBase(ctx, landing)
			if !known {
				return candidates, nil
			}
			visit.state = mergeHeld
			visits[landing.Number] = visit
			if landing.BaseRef == branch {
				candidates = append(candidates, landing)
			} else if depth < mergeLandings {
				queue = append(queue, afterMergeStep{pull: landing, depth: depth})
			}
		}
	}
	for _, visit := range visits {
		if visit.state == mergeUnknown {
			return candidates, nil
		}
	}
	return candidates, visits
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
	pull, state := c.followMerge(ctx, repo, branch, set.pulls[0])
	return mergeAnswer{state: state, commit: pull.MergeCommitSHA}
}

func (c *comparisonReader) followMerge(ctx context.Context, repo, branch string, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	for landed := 0; ; landed++ {
		merge, learned := c.mergeCommitOf(ctx, pull)
		switch {
		case !learned || pull.BaseRef == noMergedBranch:
			return delivery.MergedPullRequest{}, mergeUnknown
		case pull.BaseRef == branch:
			pull.MergeCommitSHA = merge
			return pull, mergeHeld
		case landed == mergeLandings:
			return delivery.MergedPullRequest{}, mergeAbsent
		}
		var state mergeState
		if pull, state = c.landingOf(ctx, repo, pull.BaseRef, merge); state != mergeHeld {
			return delivery.MergedPullRequest{}, state
		}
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
	pulls, err := delivery.LandingOf(ctx, c.server.deps.Store.Pool, repo, branch, c.answers)
	if err != nil {
		slog.Warn("dispatch: read the landing of a branch", "repo", repo, "branch", branch, "error", err)
	}
	set := mergeSet{pulls: pulls, read: err == nil}
	c.landingSets[key] = set
	return set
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
