package sim

import (
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// This file reads the measures of the spec's R4 from a timeline (Measure): the one code a run's
// scorecard and a record's are both read by.
//
// It reads each stretch of the timeline once, in time order, after one sort of all of them, and
// keeps the pairs of a holder and an issue that waits for a slot by the places of their members
// in each order of the line (boardOrders), so a window of hundreds of thousands of stretches is
// measured in O(n log n). The sort, the orders and the issues' keys are read once for the whole
// window and once for its first day (newMeasuring).

// Measure is the measures of R4 over tl's span, with the window's first day apart for a window
// longer than a day (assumption 6).
func Measure(tl Timeline) Scorecard {
	m := newMeasuring(tl)
	card := m.span(tl.From, tl.To)
	card.NeverStarted = tl.NeverStarted
	if tl.To.Sub(tl.From) > firstDay {
		day := m.span(tl.From, tl.From.Add(firstDay))
		day.NeverStarted = tl.NeverStarted
		card.FirstDay = &day
	}
	return card
}

// measuring is what every span Measure reads of tl reads alike: its issues' keys in order, the
// place of each holder and of each issue that waits for a slot in each order of the line, and
// each stretch of each issue as a change, in time order and by key within a moment.
type measuring struct {
	tl      Timeline
	keys    []string
	places  [boardOrders]map[placed]int
	changes []stintChange
}

// stintChange is one stretch of an issue as the sweep reads it: its moment, the issue, and the
// stand it stood in from then.
type stintChange struct {
	at    time.Time
	key   string
	stand Stand
}

// newMeasuring reads tl for its spans.
func newMeasuring(tl Timeline) measuring {
	m := measuring{tl: tl, keys: slices.Sorted(maps.Keys(tl.Issues)), places: lineOrders(tl)}
	for _, key := range m.keys {
		for _, stint := range tl.Issues[key].States {
			m.changes = append(m.changes, stintChange{at: stint.At, key: key, stand: stint.Stand})
		}
	}
	slices.SortStableFunc(m.changes, func(a, b stintChange) int { return a.at.Compare(b.at) })
	return m
}

// span is the measures of the timeline over [from, to).
func (m measuring) span(from, to time.Time) Scorecard {
	card := Scorecard{Source: m.tl.Source, From: from, To: to}
	for _, gap := range m.tl.Incomplete {
		if gap.From.Before(to) && gap.To.After(from) {
			if slices.Contains(gap.Measures, "inFlight") {
				var extra []string
				// WorkLeft reads flight just before this card's endpoint, not the
				// whole window's. Test the unresolved interval before clipping it.
				if !gap.To.Before(to) && !slices.Contains(gap.Measures, "workLeft") {
					extra = append(extra, "workLeft")
				}
				// DoneWithoutWork checks whether an issue that reached done in this
				// card's span stood in flight during that same span.
				if course := m.tl.Issues[gap.Input.Subject]; course != nil && course.doneWithoutWorkIn(from, to) &&
					!slices.Contains(gap.Measures, "doneWithoutWork") {
					extra = append(extra, "doneWithoutWork")
				}
				if len(extra) > 0 {
					gap.Measures = append(slices.Clone(gap.Measures), extra...)
				}
			}
			gap.From, gap.To = maxTime(gap.From, from), minTime(gap.To, to)
			card.Incomplete = append(card.Incomplete, gap)
		} else if slices.Contains(gap.Measures, "neverStarted") {
			// Every card copies the whole-window count, so uncertainty outside
			// this span still applies to it. Keep that source interval intact.
			gap.Measures = []string{"neverStarted"}
			card.Incomplete = append(card.Incomplete, gap)
		}
	}
	for _, activity := range m.tl.ObservedActivity {
		kept := ObservedActivity{Issue: activity.Issue}
		for _, turn := range activity.Turns {
			start, end := maxTime(turn.Start, from), minTime(orEnd(turn.End, to), to)
			if end.After(start) {
				turn.Start, turn.End = start, end
				kept.Turns = append(kept.Turns, turn)
			}
		}
		for _, pod := range activity.Pods {
			start, end := maxTime(pod.Start, from), minTime(orEnd(pod.End, to), to)
			if end.After(start) {
				pod.Start, pod.End = start, end
				kept.Pods = append(kept.Pods, pod)
			}
		}
		if len(kept.Turns) > 0 || len(kept.Pods) > 0 {
			card.ObservedActivity = append(card.ObservedActivity, kept)
		}
	}
	hours := to.Sub(from).Hours()
	counted := newSweep(from, to, m.places).run(m.changes)
	occupy := func(o occupancy) Occupancy {
		if hours <= 0 {
			return Occupancy{Max: o.max}
		}
		return Occupancy{Average: o.hours / hours, Max: o.max, Hours: o.hours}
	}
	card.InFlight = occupy(counted.inFlight)
	card.WaitOnlyForSlot = occupy(counted.waitOnlyForSlot)
	card.StartedWithoutSlot = occupy(counted.startedWithoutSlot)
	card.PastReviewHolding = occupy(counted.pastReviewHolding)
	card.PastReviewNotHolding = occupy(counted.pastReviewNotHolding)
	card.SlotHoursInTurn = counted.inTurn.hours
	card.SlotHoursNoTurn = counted.noTurn.hours
	card.R3.UnknownBindingIssueHours = counted.unknownBinding.hours
	if card.R3.UnknownBindingIssueHours > 0 {
		card.R3.Warning = unknownBindingWarning
	}
	if len(card.Incomplete) > 0 {
		var warning strings.Builder
		warning.WriteString(card.R3.Warning)
		for _, gap := range card.Incomplete {
			if warning.Len() > 0 {
				warning.WriteString("; ")
			}
			warning.WriteString("incomplete input ")
			warning.WriteString(gap.Input.Subject)
			warning.WriteString(": ")
			warning.WriteString(gap.Input.Detail)
		}
		card.R3.Warning = warning.String()
	}
	if !counted.waited || (!m.tl.PodsFrom.IsZero() && m.tl.PodsFrom.Before(to)) {
		pods := counted.waitingPods.hours
		card.WaitingPodHours = &pods
	}
	if hours > 0 {
		card.PriorityTaken = PriorityTaken{
			Rule:          counted.pairs[orderRule].priority / hours,
			Rank:          counted.pairs[orderRank].priority / hours,
			PriorityFirst: counted.pairs[orderBanded].priority / hours,
		}
	}

	card.Loops = make(map[string]LoopRounds, len(Causes))
	for _, cause := range Causes {
		card.Loops[cause] = LoopRounds{}
	}
	card.Waits = make(map[string]WaitHours, len(WaitEnders))
	for _, word := range WaitEnders {
		card.Waits[word] = WaitHours{}
	}
	var firstStarts, returns []float64
	for _, key := range m.keys {
		course := m.tl.Issues[key]
		if course.doneIn(from, to) {
			card.Done++
		}
		if course.doneWithoutWorkIn(from, to) {
			card.DoneWithoutWork++
		}
		if course.inFlightAt(to) {
			card.WorkLeft++
		}
		for _, round := range course.Loops {
			if round.Start.Before(from) || !round.Start.Before(to) {
				continue
			}
			loop := card.Loops[round.Cause]
			loop.Rounds++
			loop.Hours += minTime(orEnd(round.End, to), to).Sub(round.Start).Hours()
			card.Loops[round.Cause] = loop
		}
		for _, wait := range course.Waits {
			start, end := maxTime(wait.Start, from), minTime(orEnd(wait.End, to), to)
			if !end.After(start) {
				continue
			}
			word := wait.EndedBy
			if wait.End.IsZero() || !wait.End.Before(to) {
				word = EndedByWindowEnd
			}
			waited := card.Waits[word]
			waited.Count++
			waited.Hours += end.Sub(start).Hours()
			card.Waits[word] = waited
		}
		for _, wait := range course.LineWaits {
			if wait.At.Before(from) || !wait.At.Before(to) {
				continue
			}
			if wait.First {
				firstStarts = append(firstStarts, wait.Waited.Minutes())
				continue
			}
			returns = append(returns, wait.Waited.Minutes())
		}
	}
	card.LineWait = LineWait{FirstStart: waitMinutes(firstStarts, 0), Return: waitMinutes(returns, 0)}
	card.Urgent = m.urgent(from, to)
	card.Queues = m.queues(from, to)
	return card
}

// urgent is the wait of urgent work over [from, to), P0's and P1's apart: for each issue that
// reached the line in the span at that priority, the minutes from that moment to its first slot
// and to its done, each read to the end of the window's reach where the span holds none, which
// is a cut wait. A priority no issue reached the line at counts no issue.
func (m measuring) urgent(from, to time.Time) map[string]UrgentWait {
	end := maxTime(m.tl.End, to)
	urgent := make(map[string]UrgentWait, len(UrgentPriorities))
	for _, priority := range UrgentPriorities {
		var toSlot, toDone []float64
		cutSlot, cutDone := 0, 0
		for _, key := range m.keys {
			course := m.tl.Issues[key]
			if course.Priority != priority || course.Todo.IsZero() || course.Todo.Before(from) || !course.Todo.Before(to) {
				continue
			}
			slot, taken := end, false
			for _, given := range course.Slots {
				if !given.Before(course.Todo) && !given.After(end) {
					slot, taken = given, true
					break
				}
			}
			done, finished := end, false
			if !course.Done.IsZero() && !course.Done.Before(course.Todo) && !course.Done.After(end) {
				done, finished = course.Done, true
			}
			toSlot = append(toSlot, slot.Sub(course.Todo).Minutes())
			toDone = append(toDone, done.Sub(course.Todo).Minutes())
			if !taken {
				cutSlot++
			}
			if !finished {
				cutDone++
			}
		}
		urgent[priority] = UrgentWait{
			Issues:    len(toSlot),
			FirstSlot: waitMinutes(toSlot, cutSlot),
			Done:      waitMinutes(toDone, cutDone),
		}
	}
	return urgent
}

// queues is each repository's merge queue over [from, to): the wait of each stay that began in
// the span from its entry to its merge and to its removal, the groups the queue built again
// whose build started in the span, and the removals by cause. A stay the span's end cuts is
// counted to that end.
func (m measuring) queues(from, to time.Time) map[string]QueueMeasure {
	queues := make(map[string]QueueMeasure, len(m.tl.Queues))
	for name, queue := range m.tl.Queues {
		measure := QueueMeasure{Removals: map[string]int{}}
		for _, start := range queue.Rebuilt {
			if !start.Before(from) && start.Before(to) {
				measure.RebuiltGroups++
			}
		}
		for _, cause := range RemovalCauses {
			measure.Removals[cause] = 0
		}
		var toMerge, toRemoval []float64
		cutMerge, cutRemoval := 0, 0
		for _, stay := range queue.Stays {
			if stay.Entered.Before(from) || !stay.Entered.Before(to) {
				continue
			}
			left, ended := minTime(orEnd(stay.Exited, to), to), !stay.Exited.IsZero() && stay.Exited.Before(to)
			minutes := left.Sub(stay.Entered).Minutes()
			switch {
			case stay.Merged:
				toMerge = append(toMerge, minutes)
				if !ended {
					cutMerge++
				}
			case ended:
				toRemoval = append(toRemoval, minutes)
				cause := stay.Cause
				if cause == "" {
					cause = removalUnknown
				}
				measure.Removals[cause]++
			default:
				toRemoval = append(toRemoval, minutes)
				cutRemoval++
			}
		}
		measure.ToMerge = waitMinutes(toMerge, cutMerge)
		measure.ToRemoval = waitMinutes(toRemoval, cutRemoval)
		queues[name] = measure
	}
	return queues
}

// inFlightAt says whether the course stood in flight just before at.
func (c *Course) inFlightAt(at time.Time) bool {
	stood := false
	for _, stint := range c.States {
		if !stint.At.Before(at) {
			break
		}
		stood = stint.InFlight
	}
	return stood
}

// inFlightOver says whether the course stood in flight at some moment of [from, to): a stretch
// in flight that began before from counts where it stands on past from.
func (c *Course) inFlightOver(from, to time.Time) bool {
	for at, stint := range c.States {
		if !stint.At.Before(to) {
			break
		}
		if !stint.InFlight {
			continue
		}
		if !stint.At.Before(from) || at+1 == len(c.States) || c.States[at+1].At.After(from) {
			return true
		}
	}
	return false
}

// doneIn says whether the course reached done in the line within [from, to).
func (c *Course) doneIn(from, to time.Time) bool {
	return c.InLine && !c.Done.IsZero() && !c.Done.Before(from) && c.Done.Before(to)
}

// doneWithoutWorkIn says whether the course reached done in the line within [from, to) and stood
// in flight at no moment of it.
func (c *Course) doneWithoutWorkIn(from, to time.Time) bool {
	return c.doneIn(from, to) && !c.inFlightOver(from, to)
}

// waitMinutes is the median and the 90th percentile of the minutes, with how many of them are
// cut.
func waitMinutes(minutes []float64, cut int) WaitMinutes {
	sorted := slices.Sorted(slices.Values(minutes))
	return WaitMinutes{MedianMinutes: median(sorted), P90Minutes: percentile(sorted, 0.9), Cut: cut}
}

// median is the median of values in order, the mean of the two middle ones for an even count,
// and 0 for none.
func median(sorted []float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}

// percentile is the share-th percentile of values in order by nearest rank, and 0 for none.
func percentile(sorted []float64, share float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(share * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// minTime and maxTime are the earlier and the later of a and b.
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// The orders of the line the share of priority taken by holders is read in: the run's own
// priority rule, the recorded releases' line, which bands no priority, and today's line, banded
// by the priority admission reads, the last two side by side for a window recorded before
// priority banding (R4).
const (
	orderRule = iota
	orderRank
	orderBanded
	boardOrders
)

// lineOrders is the place of every reading of an issue tl holds as a holder or as an issue that
// waits for a slot, in each order of the line, each one sorted order.
func lineOrders(tl Timeline) [boardOrders]map[placed]int {
	seen := map[placed]bool{}
	for _, course := range tl.Issues {
		for _, stint := range course.States {
			if stint.Holds || waitsForSlot(stint.Stand) {
				seen[stint.Place] = true
			}
		}
	}
	rule := tl.Order
	if rule == nil {
		rule = rankRule{}
	}
	// comparePlaced is a total order over every field of a reading, so one sort gives the
	// line each order is read from; a rule's Order may put that line in an order of its own,
	// so each takes a line of its own.
	sorted := slices.SortedFunc(maps.Keys(seen), comparePlaced)
	var places [boardOrders]map[placed]int
	for at, order := range [boardOrders]PriorityRule{orderRule: rule, orderRank: rankRule{}, orderBanded: priorityFirstRule{}} {
		line := make([]IssueState, 0, len(sorted))
		for _, reading := range sorted {
			line = append(line, reading.state())
		}
		places[at] = make(map[placed]int, len(sorted))
		for place, state := range order.Order(line) {
			places[at][placedOf(state)] = place
		}
	}
	return places
}

// comparePlaced orders two readings of an issue in one fixed order, whatever a rule makes of
// them, so that the line a rule is given is the same line at every run of one window.
func comparePlaced(a, b placed) int {
	for _, pair := range [][2]string{{a.key, b.key}, {a.root, b.root}, {a.rank, b.rank},
		{a.rootRank, b.rootRank}, {a.priority, b.priority}} {
		if order := strings.Compare(pair[0], pair[1]); order != 0 {
			return order
		}
	}
	if a.returned != b.returned {
		if a.returned {
			return -1
		}
		return 1
	}
	if order := a.arrived.Compare(b.arrived); order != 0 {
		return order
	}
	return a.due.Compare(b.due)
}

// waitsForSlot counts slotless waiting work unless its rule proves it exempt. A link wait
// still counts here: reading (a) alone excludes Blocked, and past-review work is counted apart.
func waitsForSlot(stand Stand) bool {
	return stand.Waiting && !stand.Holds && stand.Demand != SlotExempt
}

// waitsOnlyForSlot is reading (a), unlike the broad waiter population above.
// Blocked includes a pending start's non-capacity timing constraint.
func waitsOnlyForSlot(stand Stand) bool {
	return waitsForSlot(stand) && !stand.PastReview && !stand.Blocked
}

// occupancy is a count's integral in issue-hours over a span and its largest value over any
// stretch of it.
type occupancy struct {
	count int
	hours float64
	max   int
}

// sweep reads a timeline's stands in time order over [from, to): the counts of the occupancies
// and the pairs of a holder and an issue that waits for a slot in each order of the line, and
// their integrals. waited says an issue waited for a slot over some stretch of the span.
type sweep struct {
	from, to time.Time

	inFlight, startedWithoutSlot, waitOnlyForSlot           occupancy
	pastReviewHolding, pastReviewNotHolding, inTurn, noTurn occupancy
	waitingPods, unknownBinding                             occupancy
	nHolders, nWaiting                                      int
	pairs                                                   [boardOrders]pairCount
	waited                                                  bool
}

// pairCount counts the pairs of a holder and an issue that waits for a slot in one order of the
// line: places is the place of each of them in that order, holders and waiting count them at
// each place, inverted is the pairs in which the waiting issue ranks above the holder, and
// priority the integral of the share of those pairs.
type pairCount struct {
	places           map[placed]int
	holders, waiting fenwick
	inverted         int
	priority         float64
}

// fenwick counts the members standing at each place of an order and says how many stand below a
// place, each in O(log n): a binary indexed tree.
type fenwick []int

// newFenwick is a fenwick of places places.
func newFenwick(places int) fenwick { return make(fenwick, places+1) }

// add adds delta members at place.
func (f fenwick) add(place, delta int) {
	for i := place + 1; i < len(f); i += i & -i {
		f[i] += delta
	}
}

// below is how many members stand at a place below place.
func (f fenwick) below(place int) int {
	n := 0
	for i := place; i > 0; i -= i & -i {
		n += f[i]
	}
	return n
}

// newSweep is a sweep over [from, to) of the holders and the issues that wait for a slot at
// places, in each order of the line.
func newSweep(from, to time.Time, places [boardOrders]map[placed]int) *sweep {
	s := &sweep{from: from, to: to}
	for i := range s.pairs {
		s.pairs[i] = pairCount{
			places: places[i], holders: newFenwick(len(places[i])), waiting: newFenwick(len(places[i])),
		}
	}
	return s
}

// run reads every change of changes, stretches in time order, each moment's together, and adds
// each stretch between two moments to the integrals. A moment at or after the span's end ends
// the reading: add clips every stretch from it on to nothing.
func (s *sweep) run(changes []stintChange) *sweep {
	stands := map[string]Stand{}
	previous := s.from
	for i := 0; i < len(changes); {
		at := changes[i].at
		s.add(previous, at)
		if !at.Before(s.to) {
			return s
		}
		for ; i < len(changes) && changes[i].at.Equal(at); i++ {
			s.apply(stands[changes[i].key], changes[i].stand)
			stands[changes[i].key] = changes[i].stand
		}
		previous = at
	}
	s.add(previous, s.to)
	return s
}

// add adds the stretch [a, b), clipped to the sweep's span, to every integral at the counts
// that stand over it.
func (s *sweep) add(a, b time.Time) {
	a, b = maxTime(a, s.from), minTime(b, s.to)
	if !b.After(a) {
		return
	}
	hours := b.Sub(a).Hours()
	s.waited = s.waited || s.nWaiting > 0
	for _, o := range []*occupancy{&s.inFlight, &s.startedWithoutSlot, &s.waitOnlyForSlot,
		&s.pastReviewHolding, &s.pastReviewNotHolding, &s.inTurn, &s.noTurn, &s.waitingPods, &s.unknownBinding} {
		o.hours += float64(o.count) * hours
		o.max = max(o.max, o.count)
	}
	if pairs := s.nHolders * s.nWaiting; pairs > 0 {
		for i := range s.pairs {
			s.pairs[i].priority += float64(s.pairs[i].inverted) / float64(pairs) * hours
		}
	}
}

// apply moves the counts from an issue's old stand to its new one.
func (s *sweep) apply(old, stand Stand) {
	count := func(o *occupancy, was, is bool) {
		if was {
			o.count--
		}
		if is {
			o.count++
		}
	}
	// Reading (a) of R4 is the started work not past its review whose wait has ended and that
	// waits only for a slot, and reading (b) every started issue before its review that holds
	// no slot, its waits on other issues included. Work past its review is counted apart.
	withoutSlot := func(st Stand) bool { return st.InFlight && !st.PastReview && !st.Holds }
	count(&s.inFlight, old.InFlight, stand.InFlight)
	count(&s.waitOnlyForSlot, waitsOnlyForSlot(old), waitsOnlyForSlot(stand))
	count(&s.startedWithoutSlot, withoutSlot(old), withoutSlot(stand))
	count(&s.pastReviewHolding, old.PastReview && old.Holds, stand.PastReview && stand.Holds)
	count(&s.pastReviewNotHolding, old.PastReview && !old.Holds, stand.PastReview && !stand.Holds)
	count(&s.inTurn, old.Holds && old.InTurn, stand.Holds && stand.InTurn)
	count(&s.noTurn, old.Holds && !old.InTurn, stand.Holds && !stand.InTurn)
	count(&s.waitingPods, waitsForSlot(old) && old.Pod, waitsForSlot(stand) && stand.Pod)
	unknownBinding := func(st Stand) bool { return waitsForSlot(st) && st.Demand == SlotBindingUnknown }
	count(&s.unknownBinding, unknownBinding(old), unknownBinding(stand))
	if old.Holds {
		s.holder(old.Place, -1)
	}
	if waitsForSlot(old) {
		s.waiter(old.Place, -1)
	}
	if stand.Holds {
		s.holder(stand.Place, 1)
	}
	if waitsForSlot(stand) {
		s.waiter(stand.Place, 1)
	}
}

// holder adds delta holders at the reading's place in each order of the line, and with them the
// pairs in which an issue that waits for a slot at a place above ranks above it.
func (s *sweep) holder(reading placed, delta int) {
	for i := range s.pairs {
		c := &s.pairs[i]
		place := c.places[reading]
		c.inverted += delta * c.waiting.below(place)
		c.holders.add(place, delta)
	}
	s.nHolders += delta
}

// waiter adds delta issues that wait for a slot at the reading's place in each order of the
// line, and with them the pairs in which a holder at a place below ranks below it.
func (s *sweep) waiter(reading placed, delta int) {
	for i := range s.pairs {
		c := &s.pairs[i]
		place := c.places[reading]
		c.inverted += delta * (s.nHolders - c.holders.below(place+1))
		c.waiting.add(place, delta)
	}
	s.nWaiting += delta
}
