package checkkit

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	refreshed  map[MergeRow]refreshedMerge
	generation uint64
}

type MergeRow struct {
	Repo   string `json:"-" dispatch:"private"`
	Number int    `json:"-" dispatch:"private"`
}

type refreshedMerge struct {
	pull  delivery.MergedPullRequest
	found bool
}

func (c *ComparisonReader) fillMergeTimes(ctx context.Context, rows []delivery.MergeTime) (ordered bool) {
	if len(rows) < 2 {
		return true
	}
	for index := range rows {
		row := &rows[index]
		if row.MergedAt == nil {
			if _, refreshed := c.fills.refreshed[MergeRowOf(row.Repo, row.Number)]; refreshed || row.AttributionRule < delivery.AttributionRuleVersion {
				row.MergedAt = c.mergedPull(ctx, row.Repo, row.Number).pull.MergedAt
			}
		}
		if row.MergedAt == nil {
			return false
		}
	}
	return true
}

func MergeRowOf(repo string, number int) MergeRow {
	return MergeRow{Repo: strings.ToLower(repo), Number: number}
}

func (c *ComparisonReader) mergedPull(ctx context.Context, repo string, number int) refreshedMerge {
	c.Asked.merge(repo, number)
	key := MergeRowOf(repo, number)
	if learned, refreshed := c.fills.refreshed[key]; refreshed {
		return learned
	}
	learned, refreshed := c.facts.MergedPull(ctx, repo, number)
	if c.fills.refreshed == nil {
		c.fills.refreshed = map[MergeRow]refreshedMerge{}
	}
	c.fills.refreshed[key] = learned
	if refreshed {
		c.fills.generation++
	}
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

func (c *ComparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	if len(pulls) < 2 {
		return true
	}
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	if !c.fillMergeTimes(ctx, times) {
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

func (c *ComparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if set, memoized := c.mergeSets[key]; memoized {
		return set
	}
	var pulls []delivery.MergedPullRequest
	var err error
	if linked {
		pulls, err = c.facts.MergesIn(ctx, issueKey, repo)
	} else {
		pulls, err = c.facts.Merges(ctx, issueKey)
	}
	set := mergeSet{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read the merges of a result's issue", append([]any{"issue", issueKey, "repo", repo}, apirefusal.LogFields(err)...)...)
	} else {
		set.pulls = pulls
	}
	c.mergeSets[key] = set
	return set
}

type afterMergeSelection struct {
	branch   string
	merge    mergeAnswer
	recorded []core.RecordedBase
	unread   string
	failed   bool
}

func (c *ComparisonReader) afterMergeIn(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if selection, ok := c.afterMerges[key]; ok {
		return selection
	}
	selection := c.selectAfterMerge(ctx, issueKey, repo, linked)
	c.afterMerges[key] = selection
	return selection
}

func (c *ComparisonReader) defaultBranchMerge(ctx context.Context, issueKey, repo, branch string, linked bool, pulls []delivery.MergedPullRequest) mergeAnswer {
	if newest, state := c.selectMergeCandidate(ctx, repo, pulls); state == mergeHeld && newest.BaseRef == branch {
		if landed, learned := c.mergeCommitOf(ctx, newest); learned && landed.BaseRef == branch {
			return mergeAnswer{state: mergeHeld, commit: landed.MergeCommitSHA}
		}
	}
	return c.afterMergeIn(ctx, issueKey, repo, linked).merge
}

func (c *ComparisonReader) selectAfterMerge(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: model.ReasonReadFailed, failed: true}
	}
	if len(set.pulls) == 0 && !linked {
		pulls, unread := c.childContainingPulls(ctx, issueKey, repo)
		if unread != "" {
			return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: unread, failed: true}
		}
		set.pulls = pulls
	}
	absent := mergeAnswer{state: mergeAbsent}
	if len(set.pulls) == 0 {
		return afterMergeSelection{merge: absent}
	}
	branch, read := c.defaultBranchIn(ctx, repo)
	if branch == noDefaultBranchNamed {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: branchReadReason(read)}
	}
	selection := c.newestAfterMerge(ctx, repo, branch, set.pulls)
	if c.resultBases && selection.merge.state == mergeUnknown {
		selection.recorded = exactRecordedBases(repo, branch, set.pulls)
	}
	return selection
}

func ChildContainingMerges(ctx context.Context, q core.Queryer, issue, repository string) ([]workflowstore.ContainingMerge, error) {
	project, _, err := core.IssueProject(ctx, q, issue)
	if err != nil || project == "" {
		return nil, err
	}
	return workflowstore.ChildContainingMerges(legionkit.TaskDependencyContext(ctx, core.TiedTo(project)), q, issue, repository)
}

func (c *ComparisonReader) childContainingPulls(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, string) {
	c.Asked.containingIn(issue, repo)
	candidates, err := c.facts.ContainingMerges(ctx, issue, repo)
	if err != nil {
		if !errors.Is(err, ErrCloseFactMissing) {
			slog.WarnContext(ctx, "dispatch: read protected containing merges", append([]any{"issue", issue}, apirefusal.LogFields(err)...)...)
		}
		return nil, model.ReasonReadFailed
	}
	if len(candidates) == 0 {
		return nil, ""
	}
	KeepAnswer(&c.ContainingMerges, [2]string{issue, repo}, candidates)
	var pulls []delivery.MergedPullRequest
	for _, candidate := range candidates {
		c.Asked.merge(repo, candidate.Pull)
		pull, held, err := c.facts.MergedRow(ctx, repo, candidate.Pull)
		if err != nil || !held || pull.HeadSHA != candidate.Head || pull.MergeCommitSHA != candidate.Finalized.Revision {
			return nil, model.ReasonReadFailed
		}
		carries := true
		for _, input := range candidate.Inputs {
			switch read := c.holdOf(ctx, pull.Repo, pull.MergeCommitSHA, input.Revision); read.Answer {
			case delivery.HoldUnknown:
				if read.NoReader {
					return nil, model.ReasonNoGitHubReader
				}
				return nil, model.ReasonReadFailed
			case delivery.DoesNotHold:
				carries = false
			}
		}
		if carries {
			pulls = append(pulls, pull)
		}
	}
	return pulls, ""
}

type afterMergeStep struct {
	pull  delivery.MergedPullRequest
	depth int
}

func (c *ComparisonReader) newestAfterMerge(ctx context.Context, repo, branch string, pulls []delivery.MergedPullRequest) afterMergeSelection {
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
	pull, state := c.selectMergeCandidate(ctx, repo, candidates)
	if state == mergeUnknown {
		return unknown
	}
	if state == mergeAbsent {
		selection := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeAbsent}}
		if c.resultBases && len(sideMerges) != 0 {
			side := make([]delivery.MergedPullRequest, 0, len(sideMerges))
			for _, step := range sideMerges {
				side = append(side, step.pull)
			}
			newest, state := c.selectMergeCandidate(ctx, repo, side)
			if state != mergeHeld {
				selection.recorded = exactRecordedBases(repo, branch, side)
			} else {
				landed, _ := c.mergeCommitOf(ctx, newest)
				selection.recorded = []core.RecordedBase{{Branch: newest.BaseRef, Commit: landed.MergeCommitSHA}}
			}
		}
		return selection
	}
	pull, learned := c.mergeCommitOf(ctx, pull)
	if !learned || pull.BaseRef != branch {
		return unknown
	}
	selection := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeHeld, commit: pull.MergeCommitSHA}}
	if c.resultBases {
		selection.recorded = sourcesOfLanding(visits, pull, candidates, sideMerges)
	}
	return selection
}

func (c *ComparisonReader) selectMergeCandidate(ctx context.Context, repo string, pulls []delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	var candidates []delivery.MergedPullRequest
	seen := make(map[MergeRow]struct{}, len(pulls))
	for _, pull := range pulls {
		if !strings.EqualFold(pull.Repo, repo) {
			continue
		}
		landed, known := pull.LandedMerge()
		if !known {
			return delivery.MergedPullRequest{}, mergeUnknown
		}
		key := MergeRowOf(landed.Repo, landed.Number)
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			candidates = append(candidates, landed)
		}
	}
	candidates, err := c.facts.Uncontained(ctx, repo, candidates)
	if err != nil {
		if !errors.Is(err, ErrCloseFactMissing) {
			slog.Warn("dispatch: read stored containment of branch merge candidates", append([]any{"repo", repo}, apirefusal.LogFields(err)...)...)
		}
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	if len(candidates) == 0 {
		return delivery.MergedPullRequest{}, mergeAbsent
	}
	if !c.inMergeOrder(ctx, candidates) {
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	return candidates[0], mergeHeld
}

func (c *ComparisonReader) afterMergePullBase(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.BaseRef != noMergedBranch {
		return pull, true
	}
	learned := c.mergedPull(ctx, pull.Repo, pull.Number)
	return learned.pull, learned.found && learned.pull.BaseRef != noMergedBranch
}

func (c *ComparisonReader) afterMergeLandings(ctx context.Context, repo, branch string, queue []afterMergeStep, candidates []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, map[int]landingVisit) {
	visits := make(map[int]landingVisit, len(queue)+len(candidates))
	for _, step := range queue {
		visits[step.pull.Number] = landingVisit{state: mergeHeld, commit: step.pull.MergeCommitSHA}
	}
	for _, pull := range candidates {
		visits[pull.Number] = landingVisit{state: mergeHeld, commit: pull.MergeCommitSHA}
	}
	for index := 0; index < len(queue); index++ {
		step := &queue[index]
		set := c.landingsFrom(ctx, repo, step.pull.BaseRef, landedCommit(step.pull))
		if !set.read {
			return nil, nil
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
				landed, _ := c.mergeCommitOf(ctx, step.pull)
				source = landed.MergeCommitSHA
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
				return nil, nil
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
			return nil, nil
		}
	}
	return candidates, visits
}

func (c *ComparisonReader) landingsFrom(ctx context.Context, repo, branch, merge string) mergeSet {
	c.Asked.landing(repo, branch, merge)
	key := [2]string{strings.ToLower(repo), branch}
	if set, ok := c.landingSets[key]; ok {
		return set
	}
	pulls, err := c.facts.Landings(ctx, repo, branch)
	if err != nil && !errors.Is(err, ErrCloseFactMissing) {
		slog.Warn("dispatch: read the landing of a branch", append([]any{"repo", repo, "branch", branch}, apirefusal.LogFields(err)...)...)
	}
	set := mergeSet{pulls: pulls, read: err == nil}
	c.landingSets[key] = set
	return set
}

func (c *ComparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.MergeCommitSHA == "" {
		learned := c.mergedPull(ctx, pull.Repo, pull.Number)
		if !learned.found || learned.pull.MergeCommitSHA == "" {
			return delivery.MergedPullRequest{}, false
		}
		pull = learned.pull
	}
	return pull.LandedMerge()
}

func landedCommit(pull delivery.MergedPullRequest) string {
	landed, _ := pull.LandedMerge()
	return landed.MergeCommitSHA
}

func (c *ComparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	return c.holdOf(ctx, repo, commit, merge).Answer
}

func (c *ComparisonReader) holdOf(ctx context.Context, repo, commit, merge string) core.HoldRead {
	var read core.HoldRead
	read.Answer = delivery.LandingHolds(commit, merge, func() delivery.HoldAnswer {
		c.Asked.hold(repo, commit, merge)
		key := [3]string{strings.ToLower(repo), commit, merge}
		var memoized bool
		if read, memoized = c.holdAnswers[key]; !memoized {
			read = c.facts.Holds(ctx, repo, commit, merge)
			c.holdAnswers[key] = read
		}
		return read.Answer
	})
	return read
}
