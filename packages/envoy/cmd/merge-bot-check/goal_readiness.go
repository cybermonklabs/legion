package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type goalReadiness struct {
	groups    []groupRecord
	marks     []map[int]goalMark
	stagings  []stagingRead
	sightings map[int][]goalSighting
}

type goalState int8

const (
	goalNotReady goalState = iota
	goalIsReady
	goalReadyUnknown
)

type goalMark struct {
	state  goalState
	reason string
}

type goalSighting struct {
	at time.Time
	goalMark
	rank *goalRank
}

func goalLeftOutState(left goalLeftOut) goalState {
	reason := mergebot.LeftOutReason(left.Reason)
	switch reason {
	case mergebot.LeftOutBeyondSize, mergebot.LeftOutCoolingDown:
		return goalIsReady
	case mergebot.LeftOutStackNotProven:
		switch left.OwnReadiness {
		case mergebot.OwnReadinessReady:
			return goalIsReady
		case "":
			return goalReadyUnknown
		}
		reason = mergebot.LeftOutReason(left.OwnReadiness)
	}
	if reason == mergebot.LeftOutFactNotRead || reason == mergebot.LeftOutNotJudged || reason == mergebot.LeftOutGitHubSilent {
		return goalReadyUnknown
	}
	return goalNotReady
}

func goalJudgementOrder(a, b groupRecord) int {
	return cmp.Or(cmp.Compare(a.Judgement, b.Judgement), a.PassAt.Compare(b.PassAt), cmp.Compare(a.ID, b.ID))
}

func newGoalReadiness(groups []groupRecord, stagings []stagingRead) goalReadiness {
	g := goalReadiness{sightings: map[int][]goalSighting{}}
	byPass := slices.Clone(groups)
	slices.SortStableFunc(byPass, func(a, b groupRecord) int { return cmp.Or(a.PassAt.Compare(b.PassAt), goalJudgementOrder(a, b)) })
	for _, group := range byPass {
		n := len(g.groups)
		switch {
		case n > 0 && goalJudgementOrder(group, g.groups[n-1]) <= 0:
			continue
		case n > 0 && group.PassAt.Equal(g.groups[n-1].PassAt):
			g.groups[n-1] = group
		default:
			g.groups = append(g.groups, group)
		}
	}
	g.marks = make([]map[int]goalMark, len(g.groups))
	for i, group := range g.groups {
		marks := map[int]goalMark{}
		for _, m := range group.Members {
			marks[m.Number] = goalMark{state: goalIsReady}
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{group.PassAt, marks[m.Number], m.Rank})
		}
		for _, l := range group.LeftOut {
			marks[l.Number] = goalMark{goalLeftOutState(l), l.Reason}
			g.sightings[l.Number] = append(g.sightings[l.Number], goalSighting{group.PassAt, marks[l.Number], l.Rank})
		}
		g.marks[i] = marks
	}
	for _, s := range stagings {
		if s.StartedAt.IsZero() {
			continue
		}
		g.stagings = append(g.stagings, s)
		for _, m := range s.Members {
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{s.StartedAt, goalMark{state: goalIsReady}, m.Rank})
		}
	}
	for _, seen := range g.sightings {
		slices.SortStableFunc(seen, func(a, b goalSighting) int { return a.at.Compare(b.at) })
	}
	return g
}

func (g goalReadiness) latest(at time.Time) int {
	i, _ := slices.BinarySearchFunc(g.groups, at, func(group groupRecord, at time.Time) int {
		if group.PassAt.After(at) {
			return 1
		}
		return -1
	})
	return i - 1
}

func (g goalReadiness) stateAt(number int, at time.Time) goalMark {
	for _, s := range g.stagings {
		if s.StartedAt.After(at) || (s.EndedAt != nil && !s.EndedAt.After(at)) {
			continue
		}
		for _, m := range s.Members {
			if m.Number == number {
				return goalMark{state: goalIsReady}
			}
		}
	}
	if i := g.latest(at); i >= 0 {
		return g.marks[i][number]
	}
	return goalMark{}
}

func (g goalReadiness) times(from, end time.Time) []time.Time {
	times := []time.Time{from}
	within := func(at time.Time) bool { return at.After(from) && !at.After(end) }
	for _, group := range g.groups {
		if within(group.PassAt) {
			times = append(times, group.PassAt)
		}
	}
	for _, s := range g.stagings {
		if within(s.StartedAt) {
			times = append(times, s.StartedAt)
		}
		if s.EndedAt != nil && within(*s.EndedAt) {
			times = append(times, *s.EndedAt)
		}
	}
	slices.SortFunc(times, time.Time.Compare)
	return slices.CompactFunc(times, time.Time.Equal)
}

func (g goalReadiness) candidates(from, end time.Time) []int {
	set := map[int]bool{}
	add := func(i int) {
		for number, mark := range g.marks[i] {
			if mark.state != goalNotReady {
				set[number] = true
			}
		}
	}
	if i := g.latest(from); i >= 0 {
		add(i)
	}
	for i, group := range g.groups {
		if group.PassAt.After(from) && !group.PassAt.After(end) {
			add(i)
		}
	}
	for _, s := range g.stagings {
		if s.StartedAt.After(end) || (s.EndedAt != nil && !s.EndedAt.After(from)) {
			continue
		}
		for _, m := range s.Members {
			set[m.Number] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func (g goalReadiness) inWindow(pr pullRequest, times []time.Time) (ready bool, unknownAt time.Time, reason string) {
	for _, at := range times {
		if !goalUnmerged(pr, at) {
			break
		}
		switch mark := g.stateAt(pr.Number, at); mark.state {
		case goalIsReady:
			return true, time.Time{}, ""
		case goalReadyUnknown:
			if unknownAt.IsZero() {
				unknownAt, reason = at, mark.reason
			}
		}
	}
	return false, unknownAt, reason
}

func goalUnmerged(pr pullRequest, at time.Time) bool {
	return pr.MergedAt == nil || pr.MergedAt.After(at)
}

func goalMerged(pr pullRequest, from, end time.Time) bool {
	return pr.MergedAt != nil && !pr.MergedAt.Before(from) && pr.MergedAt.Before(end)
}

func goalMergeIsOnMain(commit string, number int, onMain map[string]int) bool {
	return commit != "" && onMain[commit] == number
}

func goalLanded(pr pullRequest, from, end time.Time, onMain map[string]int) bool {
	return goalMerged(pr, from, end) && goalMergeIsOnMain(pr.MergeCommitSHA, pr.Number, onMain)
}

func goalTarget(pr pullRequest, onMain map[string]int, branch string) (target, unknown string) {
	switch {
	case goalMergeIsOnMain(pr.MergeCommitSHA, pr.Number, onMain):
		return branch, ""
	case pr.Base == "":
		return "", "its base was not read"
	case pr.Base == branch:
		return branch, ""
	case !pr.StackRead:
		return "", fmt.Sprintf("its base is %s and its stack was not read", pr.Base)
	case pr.Stack != nil:
		return pr.Stack.Trunk, ""
	}
	return pr.Base, ""
}

type goalReady struct {
	pr    pullRequest
	first time.Time
	rank  mergewindow.DeliveryRank
	wait  time.Duration
}

func goalPopulation(r *goalRecord, readiness goalReadiness, onMain map[string]int, out *result) (population []goalReady, borrowed, ready int) {
	from, end := r.From, r.end()
	facts := make(map[int]pullRequest, len(r.PullRequests))
	for _, pr := range r.PullRequests {
		facts[pr.Number] = pr
	}
	var elsewhere []string
	times := readiness.times(from, end)
	for _, number := range readiness.candidates(from, end) {
		pr, ok := facts[number]
		if !ok {
			out.unread("#%d is ready in the window and has no GitHub facts", number)
			continue
		}
		in, unknownAt, reason := readiness.inWindow(pr, times)
		if !in && unknownAt.IsZero() {
			continue
		}
		target, unknown := goalTarget(pr, onMain, r.Branch)
		switch {
		case unknown == "" && target != r.Branch:
			if in {
				elsewhere = append(elsewhere, fmt.Sprintf("#%d into %s", number, target))
			}
			continue
		case !in:
			ready++
			out.unread("#%d's readiness at %s is unknown: the latest group left it out %s, and it is ready at no time in the window", number, unknownAt.Format(time.RFC3339), reason)
			continue
		case unknown != "":
			ready++
			out.unread("#%d is ready in the window and its merge target is unknown: %s", number, unknown)
			continue
		}
		ready++
		if pr.CreatedAt.IsZero() || r.FirstGroupAt.IsZero() || pr.CreatedAt.Before(r.FirstGroupAt) {
			out.unread("#%d was created before the first recorded group", number)
			continue
		}
		var seen []goalSighting
		if r.FirstReadiness != nil {
			saved, found := r.FirstReadiness[number]
			if !found {
				out.unread("#%d has no retained first readiness record", number)
				continue
			}
			if saved.HistoryIncomplete {
				out.unread("#%d's first readiness history expired before it reopened", number)
				continue
			}
			if saved.FirstUnknownAt != nil && !saved.FirstUnknownAt.Before(pr.CreatedAt) {
				seen = append(seen, goalSighting{at: *saved.FirstUnknownAt,
					goalMark: goalMark{state: goalReadyUnknown, reason: saved.FirstUnknownReason}})
			}
			if saved.FirstReadyAt != nil && !saved.FirstReadyAt.Before(pr.CreatedAt) {
				seen = append(seen, goalSighting{at: *saved.FirstReadyAt, goalMark: goalMark{state: goalIsReady}, rank: saved.Rank})
			}
			if saved.FirstRankAt != nil && !saved.FirstRankAt.Before(pr.CreatedAt) {
				seen = append(seen, goalSighting{at: *saved.FirstRankAt, rank: saved.FirstRank})
			}
		}
		for _, s := range readiness.sightings[number] {
			if !s.at.Before(pr.CreatedAt) {
				seen = append(seen, s)
			}
		}
		if r.FirstReadiness != nil {
			slices.SortStableFunc(seen, func(a, b goalSighting) int { return a.at.Compare(b.at) })
		}
		first := slices.IndexFunc(seen, func(s goalSighting) bool { return s.state == goalIsReady && goalUnmerged(pr, s.at) })
		if first < 0 {
			out.unread("#%d has no ready record from its creation", number)
			continue
		}
		if i := slices.IndexFunc(seen[:first], func(s goalSighting) bool { return s.state == goalReadyUnknown && s.at.Before(seen[first].at) }); i >= 0 {
			out.unread("#%d's first ready record is unknown: the group of %s left it out %s, before its first ready record at %s",
				number, seen[i].at.Format(time.RFC3339), seen[i].reason, seen[first].at.Format(time.RFC3339))
			continue
		}
		rank := seen[first].rank
		if rank == nil {
			if i := slices.IndexFunc(seen, func(s goalSighting) bool { return s.rank != nil }); i >= 0 {
				rank = seen[i].rank
				borrowed++
			}
		}
		switch {
		case rank == nil:
			out.unread("#%d has no recorded rank", number)
			continue
		case !rank.Known:
			out.unread("#%d's rank was not read (%s)", number, rank.Unread)
			continue
		case rank.HasIssue && rank.IssueKey == "":
			out.unread("#%d's rank is redacted: use a Dispatch token that sees every project", number)
			continue
		case rank.HasIssue && rank.Ranked == nil:
			out.unread("#%d's rank (%s) carries no delivery order: Dispatch answered no ranked, because the record predates ranks keeping their ordering inputs or the issue that lends its effective rank is in a project this token does not see: use a Dispatch token that sees every project", number, rank.IssueKey)
			continue
		}
		stop := end
		if pr.MergedAt != nil && pr.MergedAt.Before(end) {
			stop = *pr.MergedAt
		}
		population = append(population, goalReady{pr: pr, first: seen[first].at, rank: rank.delivery(), wait: stop.Sub(seen[first].at)})
	}
	if len(elsewhere) > 0 {
		out.summary = append(out.summary, fmt.Sprintf("ready with a merge target other than %s, not counted: %s", r.Branch, strings.Join(elsewhere, ", ")))
	}
	return population, borrowed, ready
}

func goalRankOrder(a, b goalReady) int {
	switch mergewindow.CompareRank(a.rank, b.rank) {
	case mergewindow.Above:
		return -1
	case mergewindow.Below:
		return 1
	}
	return cmp.Compare(a.pr.Number, b.pr.Number)
}

func goalMedian(waits []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(waits))
	median := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		median = sorted[len(sorted)/2-1] + (median-sorted[len(sorted)/2-1])/2
	}
	return median
}

// goalReportPopulation reports the waits of the top-ranked 10% of the ready pull requests that
// merged in the window, from the first ready record to the merge, as median and largest, and names
// each of the top-ranked 10% still waiting at the window's end: an unmerged pull request has no
// wait to give.
func goalReportPopulation(r *goalRecord, readiness goalReadiness, population []goalReady, out *result) {
	if len(population) == 0 {
		return
	}
	slices.SortFunc(population, goalRankOrder)
	top := population[:(len(population)+9)/10]
	var waits []time.Duration
	var largest goalReady
	var waiting []int
	for _, p := range top {
		if p.pr.MergedAt == nil || !p.pr.MergedAt.Before(r.end()) {
			waiting = append(waiting, p.pr.Number)
			continue
		}
		if len(waits) == 0 || p.wait > largest.wait {
			largest = p
		}
		waits = append(waits, p.wait)
	}
	line := fmt.Sprintf("top-ranked 10%%: %d of %d ready pull requests; wait from the first ready head to the merge", len(top), len(population))
	switch {
	case len(waits) == 0:
		line += ": none merged"
	case len(waiting) > 0:
		line += fmt.Sprintf(", of the %d merged: median %s, largest %s (#%d)", len(waits), goalMedian(waits), largest.wait, largest.pr.Number)
	default:
		line += fmt.Sprintf(": median %s, largest %s (#%d)", goalMedian(waits), largest.wait, largest.pr.Number)
	}
	if len(waiting) > 0 {
		slices.Sort(waiting)
		line += "; waiting ready, not merged: " + listed(waiting)
	}
	out.summary = append(out.summary, line)
	goalReportWaiting(r, readiness, population, out)
}

// goalReportWaiting reports the ready pull requests not merged at the window's start and at
// each day's end, naming each whose readiness at that time is unknown.
func goalReportWaiting(r *goalRecord, readiness goalReadiness, population []goalReady, out *result) {
	reading := func(at time.Time) string {
		known := 0
		var unknown []int
		for _, p := range population {
			if !goalUnmerged(p.pr, at) {
				continue
			}
			switch readiness.stateAt(p.pr.Number, at).state {
			case goalIsReady:
				known++
			case goalReadyUnknown:
				unknown = append(unknown, p.pr.Number)
			}
		}
		if len(unknown) == 0 {
			return fmt.Sprint(known)
		}
		slices.Sort(unknown)
		return fmt.Sprintf("%d (and %s unknown)", known, listed(unknown))
	}
	days := make([]string, r.Days)
	for d := range days {
		days[d] = reading(r.From.Add(time.Duration(d+1) * 24 * time.Hour))
	}
	out.summary = append(out.summary, fmt.Sprintf("ready pull requests not merged: %s at the start; at each day's end: %s", reading(r.From), strings.Join(days, ", ")))
}
