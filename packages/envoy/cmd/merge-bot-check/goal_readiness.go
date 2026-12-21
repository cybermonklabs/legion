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

// goalReadiness answers when the bot's records make a pull request ready. At time T a pull request
// is ready when the latest recorded group at or before T lists it as a member, or leaves it out for
// a reason that keeps it ready (goalLeftOutState), or when it is a member of a staging in flight at
// T: started at or before T and not ended by then. A staging with no start time makes nothing
// ready. The latest group at or before T is, in the order Dispatch's own lookup orders groups
// (GroupAtOrBefore's judgement, then pass_at, then id), the highest of the groups whose pass_at is
// at or before T (goalJudgementOrder), since pass_at is a pod's clock and two pods' clocks can
// disagree. Where no staging in flight holds it and that group leaves it out without reading a
// fact of it, without judging it, or as a stacked layer whose stack is not proved (given before any
// readiness fact is judged), the group made no readiness judgement of it, so its readiness at T is
// unknown.
type goalReadiness struct {
	// groups are the groups that are the latest at some time, by pass time: each is above every
	// group whose pass_at is at or before its own in judgement order. The others are never the
	// latest, and make nothing ready.
	groups []groupRecord
	// marks are, for each of groups, the readiness it gives each pull request it names.
	marks []map[int]goalMark
	// stagings are those with a start time.
	stagings []stagingRead
	// sightings are each pull request's records, by time.
	sightings map[int][]goalSighting
}

// goalState is a pull request's readiness at a time.
type goalState int8

const (
	goalNotReady goalState = iota
	goalIsReady
	// goalReadyUnknown is the readiness of a pull request the latest group left out for a fact it
	// did not read (fact_not_read), without judging it (not_judged), or as a stacked layer whose
	// stack is not proved (stack_not_proven, given before any readiness fact is judged), which no
	// staging in flight holds. That group made no readiness judgement of the pull request, so it is
	// unknown whether the pull request was ready then, never "not ready".
	goalReadyUnknown
)

// goalMark is the readiness a record gives a pull request, and the reason a left-out row gives.
type goalMark struct {
	state  goalState
	reason string
}

// goalSighting is one record of a pull request: when, the readiness it gives, and the rank it
// gives (nil for a left-out row recorded before the rank was).
type goalSighting struct {
	at time.Time
	goalMark
	rank *goalRank
}

// goalLeftOutState is the readiness of a pull request a group leaves out for reason: ready where
// the group is full (beyond_size), the one reason mergebot.Build gives after it judges readiness;
// unknown where the group did not read one of its facts (fact_not_read), did not judge it
// (not_judged), or left it out as a stacked layer whose stack is not proved (stack_not_proven),
// which Build gives before it judges any readiness fact and which is no readiness fact itself; not
// ready for every other reason, a window wait (waits_for_cap, waits_for_layer) among them, since
// a window verdict other than free fails a readiness fact.
func goalLeftOutState(reason string) goalState {
	switch mergebot.LeftOutReason(reason) {
	case mergebot.LeftOutBeyondSize:
		return goalIsReady
	case mergebot.LeftOutFactNotRead, mergebot.LeftOutNotJudged, mergebot.LeftOutStackNotProven:
		return goalReadyUnknown
	}
	return goalNotReady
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
	g.marks = make([]map[int]goalMark, len(g.groups))
	for i, group := range g.groups {
		marks := map[int]goalMark{}
		for _, m := range group.Members {
			marks[m.Number] = goalMark{state: goalIsReady}
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{group.PassAt, marks[m.Number], m.Rank})
		}
		for _, l := range group.LeftOut {
			marks[l.Number] = goalMark{goalLeftOutState(l.Reason), l.Reason}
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

// stateAt is pull request number's readiness at at: ready while a staging in flight holds it, and
// otherwise the readiness the latest group at or before at gives it, not ready where that group
// does not name it.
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

// times are the times from from through end at which a readiness can change: from, and each
// group's pass and each staging's start and end after it.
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

// candidates are the pull requests the records make ready, or of unknown readiness, at some time
// from from through end, by number, merged or not: the latest group at from and each group passed
// after it name them, or a staging in flight in the window holds them.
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

// inWindow reports whether pr is ready and not merged at some time of times (goalReadiness.times
// over the window), and, where it is not, the first time at which it is not merged and its
// readiness is unknown, with the reason the latest group gave then (zero for none).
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

// goalMainBranch is the branch whose merges R10 counts, cybermonklabs/legion's default branch.
const goalMainBranch = "main"

// goalLanded reports whether pr merged into main in the window: its merge commit is a first-parent
// commit of main that GitHub's commits/pulls answer gives as pr's merge (goalOnMain).
func goalLanded(pr pullRequest, from, end time.Time, onMain map[string]int) bool {
	return goalMerged(pr, from, end) && pr.MergeCommitSHA != "" && onMain[pr.MergeCommitSHA] == pr.Number
}

// goalTarget is the branch pr merges into, its merge target, or why that is unknown: main for a
// pull request whose merge commit main's history gives as its merge (goalOnMain); else its base
// where that is main; else, read from GitHub's stack object, the trunk of the stack it is a layer
// of, so an upper layer based on the layer below targets main, open or not; else its base.
func goalTarget(pr pullRequest, onMain map[string]int) (target, unknown string) {
	switch {
	case pr.MergeCommitSHA != "" && onMain[pr.MergeCommitSHA] == pr.Number:
		return goalMainBranch, ""
	case pr.Base == "":
		return "", "its base was not read"
	case pr.Base == goalMainBranch:
		return goalMainBranch, ""
	case !pr.StackRead:
		return "", fmt.Sprintf("its base is %s and its stack was not read", pr.Base)
	case pr.Stack != nil:
		return pr.Stack.Trunk, ""
	}
	return pr.Base, ""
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

// goalPopulation reads the window's population from the records: the pull requests ready in it
// whose merge target is main (goalTarget). One whose target is another branch is left out and
// listed in the report; one whose target cannot be read is UNKNOWN. A pull request's first ready
// record is its earliest from its creation; its rank is that record's or, where that record is a
// left-out row made before the groups read answered its rank, the rank of its earliest record that
// has one (borrowed counts those). A rank not read, redacted, never recorded or with an issue and
// no ordering inputs (goalRank.Ranked) is UNKNOWN, never ranked. A pull request ready at no time in
// the window whose readiness is unknown at one is UNKNOWN, since it may belong to the population,
// and so is one with a record of unknown readiness before its first ready record, which may be
// earlier than that record. ready counts the pull requests found ready and not merged in the
// window, or perhaps ready, UNKNOWN or not.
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
		target, unknown := goalTarget(pr, onMain)
		switch {
		case unknown == "" && target != goalMainBranch:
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
		for _, s := range readiness.sightings[number] {
			if !s.at.Before(pr.CreatedAt) {
				seen = append(seen, s)
			}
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
		out.summary = append(out.summary, fmt.Sprintf("ready with a merge target other than %s, not counted: %s", goalMainBranch, strings.Join(elsewhere, ", ")))
	}
	return population, borrowed, ready
}

// goalRankOrder orders the population by delivery rank (mergewindow.CompareRank), the highest
// first, and two ranks CompareRank leaves equal, of one issue or of none, by number, so the
// top-ranked 10% is the same set whatever order the records came in.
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

// goalJudgePopulation applies R10's rules on the population: the top-ranked 10%'s median wait and
// oldest hourly wait, merges a day against their floor, and the backlog of ready pull requests not
// merged at the end against the start. merged and before are the merges into main of the window
// and of the week before, as main's first-parent history counts them (goalCheckHistory); where
// countKnown is false that count is UNKNOWN, so the floor is not judged and the other rules are. It
// also reports the median wait of the merged ones. A readiness that is unknown at an hourly
// reading, at the start or at the end makes that rule UNKNOWN only where it could change the
// rule's answer.
func goalJudgePopulation(r *goalRecord, readiness goalReadiness, population []goalReady, merged, before int, countKnown bool, out *result) {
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

	// At each hourly reading the oldest of the top-ranked 10% ready and not merged has waited at
	// most 4 hours. One of unknown readiness that has waited over 4 hours makes the reading UNKNOWN
	// unless one that is ready has too, which fails it; one that has waited 4 hours or less cannot
	// change the reading.
	type reading struct {
		at     time.Time
		number int
		wait   time.Duration
		reason string
	}
	var oldest, firstOver, firstUnknown reading
	readings, over, unknown := r.Days*24+1, 0, 0
	for hour := range readings {
		this, unread := reading{at: from.Add(time.Duration(hour) * time.Hour)}, reading{}
		for _, p := range top {
			if this.at.Before(p.first) || !goalUnmerged(p.pr, this.at) {
				continue
			}
			wait := this.at.Sub(p.first)
			switch mark := readiness.stateAt(p.pr.Number, this.at); mark.state {
			case goalIsReady:
				if this.number == 0 || wait > this.wait {
					this.number, this.wait = p.pr.Number, wait
				}
			case goalReadyUnknown:
				if unread.number == 0 || wait > unread.wait {
					unread = reading{at: this.at, number: p.pr.Number, wait: wait, reason: mark.reason}
				}
			}
		}
		if this.number != 0 && (oldest.number == 0 || this.wait > oldest.wait) {
			oldest = this
		}
		switch {
		case this.wait > goalOldestLimit:
			if over == 0 {
				firstOver = this
			}
			over++
		case unread.wait > goalOldestLimit:
			if unknown == 0 {
				firstUnknown = unread
			}
			unknown++
		}
	}
	if oldest.number == 0 {
		out.summary = append(out.summary, "oldest wait of the top-ranked 10% at the hourly readings: none ready and not merged at any reading")
	} else {
		out.summary = append(out.summary, fmt.Sprintf("oldest wait of the top-ranked 10%% at the hourly readings: %s, #%d at %s", oldest.wait, oldest.number, oldest.at.Format(time.RFC3339)))
	}
	switch {
	case over > 0:
		out.fail("at the hourly reading of %s #%d has waited %s, over 4h, the oldest of the top-ranked 10%% ready and not merged (%d of %d readings over 4h)",
			firstOver.at.Format(time.RFC3339), firstOver.number, firstOver.wait, over, readings)
	case unknown > 0:
		out.unread("at the hourly reading of %s the readiness of #%d, which has waited %s, over 4h, is unknown: the latest group left it out %s (%d of %d readings unknown)",
			firstUnknown.at.Format(time.RFC3339), firstUnknown.number, firstUnknown.wait, firstUnknown.reason, unknown, readings)
	}

	newly := 0
	for _, p := range population {
		if !p.first.Before(from) && p.first.Before(end) {
			newly++
		}
	}
	// The floor is the smaller of the week before's merges a day and the window's newly ready a day,
	// so after a week before with no merges it is 0 and cannot fail. Below the smaller of the two is
	// below both: merged/days < before/7 and merged/days < newly/days.
	days := float64(r.Days)
	mergesADay, beforeADay, newlyADay := float64(merged)/days, float64(before)/7, float64(newly)/days
	floor := fmt.Sprintf("the floor: %.2f, the smaller of the week before's merges a day and the window's newly ready a day", min(beforeADay, newlyADay))
	if before == 0 {
		floor += ", which cannot fail after a week before with no merges"
	}
	switch {
	case !countKnown:
		out.summary = append(out.summary, fmt.Sprintf("the floor is not judged: the count of merges into main is UNKNOWN; newly ready a day: %.2f", newlyADay))
	default:
		out.summary = append(out.summary, fmt.Sprintf("merges a day: %.2f; the week before's: %.2f; newly ready a day: %.2f; %s", mergesADay, beforeADay, newlyADay, floor))
		if merged < newly && merged*7 < before*r.Days {
			out.fail("merges a day %.2f fall below %s", mergesADay, floor)
		}
	}

	// No more are ready and not merged at the end than at the start. Those of unknown readiness at
	// either end bound the two counts: more known at the end than may be at the start fails, no
	// more that may be at the end than are known at the start passes, and anything between is
	// UNKNOWN.
	waiting := func(at time.Time, when string) (known int, unknown []string) {
		for _, p := range population {
			if !goalUnmerged(p.pr, at) {
				continue
			}
			switch readiness.stateAt(p.pr.Number, at).state {
			case goalIsReady:
				known++
			case goalReadyUnknown:
				unknown = append(unknown, fmt.Sprintf("#%d at the %s", p.pr.Number, when))
			}
		}
		return known, unknown
	}
	start, startUnread := waiting(from, "start")
	last, lastUnread := waiting(end, "end")
	unread := slices.Concat(startUnread, lastUnread)
	line := fmt.Sprintf("ready and not merged: %d at the start, %d at the end", start, last)
	if len(unread) > 0 {
		line += "; the readiness of " + strings.Join(unread, ", ") + " is unknown"
	}
	out.summary = append(out.summary, line)
	switch {
	case last > start+len(startUnread):
		out.fail("ready and not merged: %d at the end, more than the %d at the start", last, start+len(startUnread))
	case last+len(lastUnread) > start:
		out.unread("whether more are ready and not merged at the end than at the start is unknown: %d at the start and %d at the end, and the readiness of %s is unknown",
			start, last, strings.Join(unread, ", "))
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
