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
	goalPastLeftOut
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

const leftOutRetiredStackNotProven mergebot.LeftOutReason = "stack_not_proven"

func goalLeftOutState(left goalLeftOut) goalState {
	switch mergebot.LeftOutReason(left.Reason) {
	case mergebot.LeftOutBeyondSize, mergebot.LeftOutCoolingDown:
		return goalIsReady
	case mergebot.LeftOutFactNotRead, mergebot.LeftOutNotJudged:
		return goalReadyUnknown
	case leftOutRetiredStackNotProven:
		return goalPastLeftOut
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
			if mark.state == goalIsReady || mark.state == goalReadyUnknown {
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

func (g goalReadiness) inWindow(pr pullRequest, times []time.Time) (ready bool, at time.Time, reason string) {
	for _, t := range times {
		if !goalUnclosed(pr, t) {
			break
		}
		switch mark := g.stateAt(pr.Number, t); mark.state {
		case goalIsReady:
			return true, t, ""
		case goalReadyUnknown:
			if at.IsZero() {
				at, reason = t, mark.reason
			}
		}
	}
	return false, at, reason
}

func goalUnclosed(pr pullRequest, at time.Time) bool {
	return (pr.MergedAt == nil || pr.MergedAt.After(at)) && (pr.ClosedAt == nil || pr.ClosedAt.After(at))
}

func goalOpen(pr pullRequest, at time.Time) bool {
	return !pr.CreatedAt.After(at) && goalUnclosed(pr, at)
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

type goalChains struct {
	branch    string
	onMain    map[string]int
	facts     map[int]pullRequest
	byHeadRef map[string][]int
	bases     map[string][]goalBasedPull
}

func newGoalChains(r *goalRecord, onMain map[string]int) goalChains {
	c := goalChains{branch: r.Branch, onMain: onMain, facts: make(map[int]pullRequest, len(r.PullRequests)), byHeadRef: map[string][]int{}, bases: map[string][]goalBasedPull{}}
	for _, pr := range r.PullRequests {
		c.facts[pr.Number] = pr
		if pr.HeadRef != "" && !pr.CrossRepository {
			c.byHeadRef[pr.HeadRef] = append(c.byHeadRef[pr.HeadRef], pr.Number)
		}
	}
	for _, base := range r.Bases {
		c.bases[base.Branch] = append(c.bases[base.Branch], base.PullRequests...)
	}
	return c
}

func (c goalChains) forked(branch string, at time.Time) (forked, known bool) {
	open := map[int]bool{}
	for _, pr := range c.facts {
		if pr.Base == branch && goalOpen(pr, at) {
			open[pr.Number] = true
		}
	}
	listed, read := c.bases[branch]
	for _, pr := range listed {
		if !pr.CreatedAt.After(at) && (pr.ClosedAt == nil || pr.ClosedAt.After(at)) {
			open[pr.Number] = true
		}
	}
	return len(open) > 1, read || len(open) > 1
}

func (c goalChains) target(pr pullRequest, at time.Time, seen map[int]bool) (target, unknown string) {
	switch {
	case goalMergeIsOnMain(pr.MergeCommitSHA, pr.Number, c.onMain):
		return c.branch, ""
	case pr.Base == "":
		return "", "its base was not read"
	case pr.Base == c.branch:
		return c.branch, ""
	case !pr.StackRead:
		return "", fmt.Sprintf("its base is %s and its stack was not read", pr.Base)
	case pr.Stack != nil:
		return pr.Stack.Trunk, ""
	}
	below := slices.DeleteFunc(slices.Clone(c.byHeadRef[pr.Base]), func(n int) bool { return !goalOpen(c.facts[n], at) })
	if pr.MergedAt != nil || len(below) == 0 || slices.ContainsFunc(below, func(n int) bool { return seen[n] }) {
		return pr.Base, ""
	}
	forked, known := c.forked(pr.Base, at)
	switch {
	case forked:
		return pr.Base, ""
	case len(below) > 1:
		names := make([]string, len(below))
		for i, n := range slices.Sorted(slices.Values(below)) {
			names[i] = fmt.Sprintf("#%d", n)
		}
		return "", fmt.Sprintf("its base %s is the head branch of more than one pull request: %s", pr.Base, strings.Join(names, ", "))
	case !known:
		return "", fmt.Sprintf("the record holds no read of the pull requests based on its base %s, so whether the chain forks there is unknown", pr.Base)
	}
	seen[pr.Number] = true
	if target, unknown = c.target(c.facts[below[0]], at, seen); unknown != "" {
		return "", fmt.Sprintf("its base %s is the head branch of #%d, whose merge target is unknown: %s", pr.Base, below[0], unknown)
	}
	return target, ""
}

type goalReady struct {
	pr    pullRequest
	first time.Time
	rank  mergewindow.DeliveryRank
	wait  time.Duration
}

func goalPopulation(r *goalRecord, readiness goalReadiness, onMain map[string]int, out *result) (population []goalReady, borrowed, ready int) {
	from, end := r.From, r.end()
	chains := newGoalChains(r, onMain)
	var elsewhere []string
	times := readiness.times(from, end)
	for _, number := range readiness.candidates(from, end) {
		pr, ok := chains.facts[number]
		if !ok {
			out.unread("#%d is ready in the window and has no GitHub facts", number)
			continue
		}
		in, at, reason := readiness.inWindow(pr, times)
		if at.IsZero() {
			continue
		}
		target, unknown := chains.target(pr, at, map[int]bool{})
		switch {
		case unknown == "" && target != r.Branch:
			if in {
				elsewhere = append(elsewhere, fmt.Sprintf("#%d into %s", number, target))
			}
			continue
		case !in:
			ready++
			out.unread("#%d's readiness at %s is unknown: the latest group left it out %s, and it is ready at no time in the window", number, at.Format(time.RFC3339), reason)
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
		for _, s := range readiness.sightings[number] {
			if !s.at.Before(pr.CreatedAt) {
				seen = append(seen, s)
			}
		}
		first := slices.IndexFunc(seen, func(s goalSighting) bool { return s.state == goalIsReady && goalUnclosed(pr, s.at) })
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
		for _, t := range []*time.Time{pr.MergedAt, pr.ClosedAt} {
			if t != nil && t.Before(stop) {
				stop = *t
			}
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
			if goalUnclosed(p.pr, r.end()) {
				waiting = append(waiting, p.pr.Number)
			}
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
			if !goalUnclosed(p.pr, at) {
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
