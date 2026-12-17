package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// goalReadiness answers when the bot's records make a pull request ready. At time T a pull request
// is ready when the latest recorded group at or before T lists it as a member, or leaves it out for
// a reason that keeps it ready (goalReadyLeftOut), or when it is a member of a staging in flight at
// T: started at or before T and not ended by then. A staging with no start time makes nothing
// ready. The latest group at or before T is the one Dispatch's own lookup takes
// (GroupAtOrBefore): of the groups whose pass_at is at or before T, the highest in judgement order
// (goalJudgementOrder), since pass_at is a pod's clock and two pods' clocks can disagree.
type goalReadiness struct {
	// groups are the groups that are the latest at some time, by pass time: each is above every
	// group whose pass_at is at or before its own in judgement order. The others are never the
	// latest, and make nothing ready.
	groups []groupRecord
	ready  []map[int]bool
	// stagings are those with a start time.
	stagings []stagingRead
	// sightings are each pull request's records, by time.
	sightings map[int][]goalSighting
}

// goalSighting is one record of a pull request: when, whether it made the pull request ready, and
// the rank it gives (nil for a left-out row recorded before the rank was).
type goalSighting struct {
	at    time.Time
	ready bool
	rank  *goalRank
}

// goalLeftOutStackNotProven is the reason the bot gives a stacked layer it leaves out while its
// stack is not proved. The bot gains the reason later (it is in no mergebot constant yet); a pull
// request left out for it is ready.
const goalLeftOutStackNotProven = "stack_not_proven"

// goalReadyLeftOut reports whether a group that leaves a pull request out for reason keeps it
// ready: the group is full (beyond_size), the queue cap holds it (waits_for_cap), or its stack is
// not proved yet (stack_not_proven).
func goalReadyLeftOut(reason string) bool {
	return reason == string(mergebot.LeftOutBeyondSize) || reason == string(mergebot.LeftOutWaitsForCap) || reason == goalLeftOutStackNotProven
}

// goalJudgementOrder orders two groups as Dispatch orders them (DayGroups, GroupAtOrBefore): by
// judgement, then pass_at, then id. A recheck of one judgement that changed the group keeps the
// judgement and has a later pass_at.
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
			// A judgement below the latest group recorded at or before its pass_at, which a pod
			// clock behind the others' put later: never the latest group.
			continue
		case n > 0 && group.PassAt.Equal(g.groups[n-1].PassAt):
			g.groups[n-1] = group
		default:
			g.groups = append(g.groups, group)
		}
	}
	g.ready = make([]map[int]bool, len(g.groups))
	for i, group := range g.groups {
		ready := map[int]bool{}
		for _, m := range group.Members {
			ready[m.Number] = true
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{group.PassAt, true, m.Rank})
		}
		for _, l := range group.LeftOut {
			if goalReadyLeftOut(l.Reason) {
				ready[l.Number] = true
			}
			g.sightings[l.Number] = append(g.sightings[l.Number], goalSighting{group.PassAt, goalReadyLeftOut(l.Reason), l.Rank})
		}
		g.ready[i] = ready
	}
	for _, s := range stagings {
		if s.StartedAt.IsZero() {
			continue
		}
		g.stagings = append(g.stagings, s)
		for _, m := range s.Members {
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{s.StartedAt, true, m.Rank})
		}
	}
	for _, seen := range g.sightings {
		slices.SortStableFunc(seen, func(a, b goalSighting) int { return a.at.Compare(b.at) })
	}
	return g
}

// latest is the index of the latest group at or before at, -1 for none.
func (g goalReadiness) latest(at time.Time) int {
	i, _ := slices.BinarySearchFunc(g.groups, at, func(group groupRecord, at time.Time) int {
		if group.PassAt.After(at) {
			return 1
		}
		return -1
	})
	return i - 1
}

func (g goalReadiness) readyAt(number int, at time.Time) bool {
	if i := g.latest(at); i >= 0 && g.ready[i][number] {
		return true
	}
	for _, s := range g.stagings {
		if s.StartedAt.After(at) || (s.EndedAt != nil && !s.EndedAt.After(at)) {
			continue
		}
		for _, m := range s.Members {
			if m.Number == number {
				return true
			}
		}
	}
	return false
}

// candidates are the pull requests the records make ready at some time from from through end, by
// number, merged or not: readiness changes only at a group's pass and a staging's start or end,
// so it is read at from and at each pass and start after it.
func (g goalReadiness) candidates(from, end time.Time) []int {
	set := map[int]bool{}
	if i := g.latest(from); i >= 0 {
		maps.Copy(set, g.ready[i])
	}
	for i, group := range g.groups {
		if group.PassAt.After(from) && !group.PassAt.After(end) {
			maps.Copy(set, g.ready[i])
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

// readyUnmergedIn reports whether pr is ready and not merged at some time from from through end.
func (g goalReadiness) readyUnmergedIn(pr pullRequest, from, end time.Time) bool {
	if g.readyAt(pr.Number, from) && goalUnmerged(pr, from) {
		return true
	}
	for i, group := range g.groups {
		if group.PassAt.After(from) && !group.PassAt.After(end) && g.ready[i][pr.Number] && goalUnmerged(pr, group.PassAt) {
			return true
		}
	}
	for _, s := range g.stagings {
		if !s.StartedAt.After(from) || s.StartedAt.After(end) || !goalUnmerged(pr, s.StartedAt) {
			continue
		}
		for _, m := range s.Members {
			if m.Number == pr.Number {
				return true
			}
		}
	}
	return false
}

func goalUnmerged(pr pullRequest, at time.Time) bool {
	return pr.MergedAt == nil || pr.MergedAt.After(at)
}

func goalMerged(pr pullRequest, from, end time.Time) bool {
	return pr.MergedAt != nil && !pr.MergedAt.Before(from) && pr.MergedAt.Before(end)
}

// goalReady is a pull request of the window's population: ready and not merged at some time in the
// window. first is the time of its first ready record, rank its rank there, and wait the time from
// first to its merge, or to the window's end where it did not merge in the window.
type goalReady struct {
	pr    pullRequest
	first time.Time
	rank  mergewindow.DeliveryRank
	wait  time.Duration
}

// goalPopulation reads the window's population from the records. A pull request's first ready
// record is its earliest from its creation; its rank is that record's or, where that record is a
// left-out row made before the groups read answered its rank, the rank of its earliest record that
// has one (borrowed counts those). A rank not read, redacted or never recorded is UNKNOWN, never
// ranked. ready counts the pull requests found ready and not merged in the window, UNKNOWN or not.
func goalPopulation(r *goalRecord, readiness goalReadiness, out *result) (population []goalReady, borrowed, ready int) {
	from, end := r.From, r.end()
	facts := make(map[int]pullRequest, len(r.PullRequests))
	for _, pr := range r.PullRequests {
		facts[pr.Number] = pr
	}
	for _, number := range readiness.candidates(from, end) {
		pr, ok := facts[number]
		if !ok {
			out.unread("#%d is ready in the window and has no GitHub facts", number)
			continue
		}
		if !readiness.readyUnmergedIn(pr, from, end) {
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
		first := slices.IndexFunc(seen, func(s goalSighting) bool { return s.ready && goalUnmerged(pr, s.at) })
		if first < 0 {
			out.unread("#%d has no ready record from its creation", number)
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
		}
		stop := end
		if pr.MergedAt != nil && pr.MergedAt.Before(end) {
			stop = *pr.MergedAt
		}
		population = append(population, goalReady{pr: pr, first: seen[first].at, rank: rank.delivery(), wait: stop.Sub(seen[first].at)})
	}
	return population, borrowed, ready
}

// goalRankOrder orders the population by delivery rank (mergewindow.CompareRank), the highest
// first, and two ranks CompareRank leaves equal by board rank, project and number, so the
// top-ranked 10% is the same set whatever order the records came in.
func goalRankOrder(a, b goalReady) int {
	switch mergewindow.CompareRank(a.rank, b.rank) {
	case mergewindow.Above:
		return -1
	case mergewindow.Below:
		return 1
	}
	return cmp.Or(cmp.Compare(a.rank.BoardRank, b.rank.BoardRank), cmp.Compare(a.rank.Project, b.rank.Project), cmp.Compare(a.pr.Number, b.pr.Number))
}

func goalMedian(waits []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(waits))
	median := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		median = sorted[len(sorted)/2-1] + (median-sorted[len(sorted)/2-1])/2
	}
	return median
}

// goalJudgePopulation applies R10's rules on the population: the top-ranked 10%'s median wait and
// oldest hourly wait, merges a day against their floor, and the backlog of ready pull requests not
// merged at the end against the start. It also reports the median wait of the merged ones.
func goalJudgePopulation(r *goalRecord, readiness goalReadiness, population []goalReady, out *result) {
	from, end := r.From, r.end()
	slices.SortFunc(population, goalRankOrder)
	top := population[:(len(population)+9)/10]
	waits := make([]time.Duration, len(top))
	for i, p := range top {
		waits[i] = p.wait
	}
	median := goalMedian(waits)
	out.summary = append(out.summary, fmt.Sprintf("top-ranked 10%%: %d of %d ready pull requests; median wait %s", len(top), len(population), median))
	if median > goalMedianLimit {
		out.fail("top-ranked 10%% median wait %s exceeds 2h (%d of %d ready pull requests)", median, len(top), len(population))
	}

	type reading struct {
		at     time.Time
		number int
		wait   time.Duration
	}
	var oldest, firstOver reading
	readings, over := r.Days*24+1, 0
	for hour := range readings {
		this := reading{at: from.Add(time.Duration(hour) * time.Hour)}
		for _, p := range top {
			if this.at.Before(p.first) || !goalUnmerged(p.pr, this.at) || !readiness.readyAt(p.pr.Number, this.at) {
				continue
			}
			if wait := this.at.Sub(p.first); this.number == 0 || wait > this.wait {
				this.number, this.wait = p.pr.Number, wait
			}
		}
		if this.number != 0 && (oldest.number == 0 || this.wait > oldest.wait) {
			oldest = this
		}
		if this.wait > goalOldestLimit {
			if over == 0 {
				firstOver = this
			}
			over++
		}
	}
	if oldest.number == 0 {
		out.summary = append(out.summary, "oldest wait of the top-ranked 10% at the hourly readings: none ready and not merged at any reading")
	} else {
		out.summary = append(out.summary, fmt.Sprintf("oldest wait of the top-ranked 10%% at the hourly readings: %s, #%d at %s", oldest.wait, oldest.number, oldest.at.Format(time.RFC3339)))
	}
	if over > 0 {
		out.fail("at the hourly reading of %s #%d has waited %s, over 4h, the oldest of the top-ranked 10%% ready and not merged (%d of %d readings over 4h)",
			firstOver.at.Format(time.RFC3339), firstOver.number, firstOver.wait, over, readings)
	}

	// goalCheckMerged has held GitHub's merged search of the window to the facts: the count is the
	// search's.
	merged, newly := len(r.Merged), 0
	for _, p := range population {
		if !p.first.Before(from) && p.first.Before(end) {
			newly++
		}
	}
	// The floor is the smaller of the week before's merges a day and the window's newly ready a day,
	// and newly ready a day alone after a week before with no merges, so the floor can still fail.
	// Below the smaller of the two is below both: merged/days < before/7 and merged/days < newly/days.
	days := float64(r.Days)
	mergesADay, beforeADay, newlyADay := float64(merged)/days, float64(len(r.MergedBefore))/7, float64(newly)/days
	floor, which, below := min(beforeADay, newlyADay), "the smaller of the week before's merges a day and the window's newly ready a day", merged < newly && merged*7 < len(r.MergedBefore)*r.Days
	if len(r.MergedBefore) == 0 {
		floor, which, below = newlyADay, "the window's newly ready a day, since the week before had no merges", merged < newly
	}
	out.summary = append(out.summary, fmt.Sprintf("merges a day: %.2f; the week before's: %.2f; newly ready a day: %.2f; the floor: %.2f, %s", mergesADay, beforeADay, newlyADay, floor, which))
	if below {
		out.fail("merges a day %.2f fall below the floor %.2f, %s", mergesADay, floor, which)
	}

	waiting := func(at time.Time) int {
		count := 0
		for _, p := range population {
			if goalUnmerged(p.pr, at) && readiness.readyAt(p.pr.Number, at) {
				count++
			}
		}
		return count
	}
	start, last := waiting(from), waiting(end)
	out.summary = append(out.summary, fmt.Sprintf("ready and not merged: %d at the start, %d at the end", start, last))
	if last > start {
		out.fail("ready and not merged: %d at the end, more than the %d at the start", last, start)
	}

	var mergedWaits []time.Duration
	for _, p := range population {
		if goalMerged(p.pr, from, end) {
			mergedWaits = append(mergedWaits, p.wait)
		}
	}
	if len(mergedWaits) == 0 {
		out.summary = append(out.summary, "median wait of the merged pull requests: none merged")
	} else {
		out.summary = append(out.summary, fmt.Sprintf("median wait of the %d merged pull requests: %s", len(mergedWaits), goalMedian(mergedWaits)))
	}
}
