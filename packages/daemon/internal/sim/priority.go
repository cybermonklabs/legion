package sim

import (
	"cmp"
	"slices"
	"strings"
)

// bands are the priority bands a banded line stands in, in their order, and noPriority is the
// band of an issue Dispatch resolves no priority for, which stands after P3.
var (
	bands      = []string{"P0", "P1", "P2", "P3"}
	noPriority = len(bands)
)

// band is the place of a priority among the bands: noPriority for an issue with none.
func band(priority string) int {
	if place := slices.Index(bands, priority); place >= 0 {
		return place
	}
	return noPriority
}

// lineComparer is a priority rule whose order is a sort of the line by comparing two issues at
// a time, a tie of the comparison falling to the issues' places in the line given: the run
// reorders such a line by taking out the issues whose readings moved and putting each back
// where the comparison puts it (run.ranks).
type lineComparer interface {
	compareStates(a, b *IssueState) int
}

// rankRule is the line of the recorded releases, which bands no priority: the work that came
// back stands first, oldest first, and the work that never started after it, by its tree root's
// board rank and then by its own.
type rankRule struct{}

// Order answers line in the recorded releases' order.
func (rankRule) Order(line []IssueState) []IssueState { return recordedOrder(line) }

func (rankRule) compareStates(a, b *IssueState) int { return compareLine(a, b, 0, 0) }

// priorityFirstRule is that line banded by the priority admission reads of each issue — the one
// Dispatch resolves for it, else its own (IssueState.Priority) — P0 first and the issues with
// no priority last, as the daemon's own line stands today.
type priorityFirstRule struct{}

// Order answers line banded by priority, each band holding the recorded releases' order. One
// stable sort by the band and then by the recorded releases' order is that line's stable sort
// by the band alone.
func (priorityFirstRule) Order(line []IssueState) []IssueState { return orderLine(line, true) }

func (priorityFirstRule) compareStates(a, b *IssueState) int {
	return compareLine(a, b, band(a.Priority), band(b.Priority))
}

// recordedOrder is the line the recorded releases ran: the work that came back first, oldest
// first by the moment its next start fell due, and then the work that never started, by its
// tree root's board rank and then by its own. Each tie falls to the issue key, so one window
// gives one line. A rule is read over issues outside a line too — the issues of a repository's
// pull requests, whose delivery order a merge rule asks for — and an issue of those waiting to
// make no start carries no moment and stands before those that wait at one.
func recordedOrder(line []IssueState) []IssueState { return orderLine(line, false) }

// orderLine puts line in the recorded releases' order, within each priority band where banded
// says so, in place, and answers it.
func orderLine(line []IssueState, banded bool) []IssueState {
	if len(line) < 2 {
		return line
	}
	// Sort positions rather than the pointer-rich states. The sort moves machine words;
	// applying its permutation moves each state once. A tie of every key falls to the place
	// in the line given, so the sort's order is the one a stable sort gives, and each issue's
	// band is read once, where the line is banded.
	positions := make([]int, len(line))
	for i := range positions {
		positions[i] = i
	}
	var bandOf []int
	if banded {
		bandOf = make([]int, len(line))
		for i := range line {
			bandOf[i] = band(line[i].Priority)
		}
	}
	slices.SortFunc(positions, func(i, j int) int {
		aBand, bBand := 0, 0
		if banded {
			aBand, bBand = bandOf[i], bandOf[j]
		}
		return cmp.Or(compareLine(&line[i], &line[j], aBand, bBand), cmp.Compare(i, j))
	})
	for i := range line {
		if positions[i] == i {
			continue
		}
		saved := line[i]
		for at := i; ; {
			next := positions[at]
			positions[at] = at
			if next == i {
				line[at] = saved
				break
			}
			line[at] = line[next]
			at = next
		}
	}
	return line
}

// compareLine orders two issues of a line by the recorded releases' order within their bands
// (aBand and bBand, each 0 for a line banded by none): the work that came back first, oldest
// first by the moment its next start fell due, and then the work that never started, by its tree
// root's board rank and then by its own.
func compareLine(a, b *IssueState, aBand, bBand int) int {
	if order := cmp.Compare(aBand, bBand); order != 0 {
		return order
	}
	switch {
	case a.Returned != b.Returned:
		if a.Returned {
			return -1
		}
		return 1
	case a.Returned:
		if order := a.Due.Compare(b.Due); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	case a.Root != b.Root:
		// A root of its own tree compares by its own rank, which is its tree root's; a child
		// takes its tree root's place in the board's order and then its own.
		return byRank(a.RootRank, a.Root, b.RootRank, b.Root)
	}
	return byRank(a.Rank, a.Key, b.Rank, b.Key)
}

// byRank orders two issues by their board rank keys, the smaller in byte order ranking higher,
// a tie falling to their issue keys.
func byRank(rank, key, otherRank, otherKey string) int {
	if ranks := strings.Compare(rank, otherRank); ranks != 0 {
		return ranks
	}
	return strings.Compare(key, otherKey)
}

// places is the place of each issue of line in the order rule puts it in, counted from the
// front of the line. R4's "priority taken by holders" reads the place of each holder and of
// each issue waiting for a slot through it, in the line's own order under the rule the run
// names and never through the record's own line; a window the record holds from before
// priority banding is read in both orders, `rank` and `priority-first`, side by side, which
// the measure gives as `priorityTaken.rank` and `priorityTaken.priorityFirst`. The line a
// caller gives is left as it was: a rule may order a line in place.
func places(rule PriorityRule, line []IssueState) map[string]int {
	ordered := rule.Order(slices.Clone(line))
	out := make(map[string]int, len(ordered))
	for place, state := range ordered {
		out[state.Key] = place
	}
	return out
}

func init() {
	mustRegister(Priority, Rule[PriorityRule]{
		Name: lineByRank,
		Doc:  "the recorded releases' line: the work that came back oldest first, then new work by its tree root's board rank and its own",
		New:  func(Params) (PriorityRule, error) { return rankRule{}, nil },
	})
	mustRegister(Priority, Rule[PriorityRule]{
		Name: lineByPriorityFirst,
		Doc:  "that line banded by the priority admission reads, P0 first and the issues with no priority last",
		New:  func(Params) (PriorityRule, error) { return priorityFirstRule{}, nil },
	})
}
