package sim

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// This file is the simulator's model of the delivery rank decision Dispatch makes for the
// daemon's waiting line. The decision itself lives in an internal package of Dispatch's own Go
// module, which this module cannot import, so the model is a port of it, from the commits the
// tests of this step name.
//
// The delivery rank setting's spec, version 8, states the order the model follows. Each
// project reads its issues' ranks one of two ways, priority first or board rank alone, and an
// issue's base rank is what that setting reads of it (its R1). In each band the work that came
// back stands first, oldest first, and then each new start by its own effective rank and never
// by its tree root's place; with priority first each priority is one band and an entry's band
// is the highest priority of its effective rank, and with board rank alone the whole line is
// one band (its R2). An unfinished start prerequisite — the target of a `blocked_by` link —
// ranks at least as high as each issue it blocks, through every unfinished link of a chain,
// and the lent rank never lowers its own (its R4). An issue's effective rank is the set of its
// own rank and each rank it takes that way; a set drops only the ranks strictly below another
// member, and an issue stands above another only where one rank of its set stands strictly
// above every rank of the other's.

// rankSetting is the way a project reads its issues' ranks.
type rankSetting string

const (
	// priorityFirstSetting reads the priority admission reads and then the board rank.
	priorityFirstSetting rankSetting = "priority-first"
	// boardRankAloneSetting reads the board rank alone.
	boardRankAloneSetting rankSetting = "board-rank-alone"
)

// rankBase is one issue's rank as the setting of its own project reads it: the place of the
// priority admission reads for it (noPriority for none) and its board rank key, the smaller in
// byte order ranking higher.
type rankBase struct {
	issue    string
	project  string
	setting  rankSetting
	priority int
	board    string
}

// rankOrder is the relation between two base ranks, noOrder where they do not compare.
type rankOrder int

const (
	ranksHigher rankOrder = -1
	ranksSame   rankOrder = 0
	ranksBelow  rankOrder = 1
	noOrder     rankOrder = 2
)

// compareRanks reads each rank under the setting of its own project. Two ranks of one project
// carry one setting. In one project, priority first compares the priority and then the board
// rank, and board rank alone the board rank; between two projects that both rank by priority
// first the higher priority stands higher and equal priorities give no order; and where either
// project ranks by board rank alone there is no order.
func compareRanks(a, b rankBase) rankOrder {
	if a.issue == b.issue {
		return ranksSame
	}
	if a.project != b.project {
		if a.setting == priorityFirstSetting && b.setting == priorityFirstSetting {
			if order := cmp.Compare(a.priority, b.priority); order != 0 {
				return rankOrder(order)
			}
		}
		return noOrder
	}
	if a.setting == priorityFirstSetting {
		if order := cmp.Compare(a.priority, b.priority); order != 0 {
			return rankOrder(order)
		}
	}
	return rankOrder(strings.Compare(a.board, b.board))
}

// normalizeRanks is the effective rank a set of ranks gives: it drops each rank strictly below
// another member, keeps one rank of each group of equal ranks, and keeps the ranks that do not
// compare.
func normalizeRanks(ranks []rankBase) []rankBase {
	if len(ranks) < 2 {
		return slices.Clone(ranks)
	}
	// Between projects only differing priorities compare, and within one project only its best
	// rank stands, so no pair of the input is read twice.
	best := make(map[string]int, len(ranks))
	bestPriority := noPriority
	for i, rank := range ranks {
		if rank.setting == priorityFirstSetting {
			bestPriority = min(bestPriority, rank.priority)
		}
		if at, held := best[rank.project]; !held || compareRanks(rank, ranks[at]) == ranksHigher {
			best[rank.project] = i
		}
	}
	effective := make([]rankBase, 0, len(best))
	for i, rank := range ranks {
		if best[rank.project] == i && (rank.setting != priorityFirstSetting || rank.priority == bestPriority) {
			effective = append(effective, rank)
		}
	}
	return effective
}

// ranksAbove says whether one rank of a stands strictly above every rank of b. A rank with no
// order against a rank of b establishes nothing.
func ranksAbove(a, b []rankBase) bool {
	for _, rank := range a {
		if !slices.ContainsFunc(b, func(other rankBase) bool { return compareRanks(rank, other) != ranksHigher }) {
			return true
		}
	}
	return false
}

// allBand is the one band of board rank alone, which stands after the band of the issues with
// no priority, and bandCount is every band a line stands in.
var (
	allBand   = noPriority + 1
	bandCount = allBand + 1
)

// bandOf is the band an effective rank stands in under setting: the highest priority of a rank
// of a project that ranks by priority first, and the one band under board rank alone.
func bandOf(setting rankSetting, effective []rankBase) int {
	if setting == boardRankAloneSetting {
		return allBand
	}
	best := noPriority
	for _, rank := range effective {
		if rank.setting == priorityFirstSetting {
			best = min(best, rank.priority)
		}
	}
	return best
}

// rankCandidate is one new start a band orders: the issue, its own base rank and its effective
// ranks.
type rankCandidate struct {
	state     IssueState
	base      rankBase
	effective []rankBase
}

// startOrder is the order a band's new starts take a slot in: next is a candidate that no
// candidate left stands above, and where more than one can go next, the one with the highest
// own base rank goes first and then the one with the lower issue key.
func startOrder(candidates []rankCandidate) []IssueState {
	if order, comparable := singleProjectStarts(candidates); comparable {
		return order
	}
	order := make([]IssueState, 0, len(candidates))
	above := make([][]int, len(candidates))
	count := make([]int, len(candidates))
	for i, candidate := range candidates {
		for j := i + 1; j < len(candidates); j++ {
			switch other := candidates[j]; {
			case ranksAbove(candidate.effective, other.effective):
				above[i] = append(above[i], j)
				count[j]++
			case ranksAbove(other.effective, candidate.effective):
				above[j] = append(above[j], i)
				count[i]++
			}
		}
	}
	// Taken stands at -1 for a candidate the order already holds.
	for range candidates {
		next := -1
		for i, left := range count {
			if left >= 0 && (next < 0 || goesFirst(candidates, count, i, next)) {
				next = i
			}
		}
		order = append(order, candidates[next].state)
		count[next] = -1
		for _, lower := range above[next] {
			count[lower]--
		}
	}
	return order
}

// singleProjectStarts orders a band whose effective ranks and own ranks all belong to one
// project under one setting. Each effective set then holds one rank and all those ranks
// compare: the dependency graph is a total order of effective ranks, with each tie ordered by
// own rank and issue key. Sorting that order gives the same choices as startOrder's graph walk
// without comparing every pair. Mixed projects keep the graph walk because their ranks can
// have no order against one another.
func singleProjectStarts(candidates []rankCandidate) ([]IssueState, bool) {
	if len(candidates) == 0 {
		return []IssueState{}, true
	}
	first := candidates[0].base
	for _, candidate := range candidates {
		if len(candidate.effective) != 1 || candidate.base.project != first.project ||
			candidate.base.setting != first.setting || candidate.effective[0].project != first.project ||
			candidate.effective[0].setting != first.setting {
			return nil, false
		}
	}
	positions := make([]int, len(candidates))
	for i := range positions {
		positions[i] = i
	}
	slices.SortStableFunc(positions, func(i, j int) int {
		a, b := &candidates[i], &candidates[j]
		if order := compareRanks(a.effective[0], b.effective[0]); order != ranksSame {
			return int(order)
		}
		if order := compareRanks(a.base, b.base); order != ranksSame {
			return int(order)
		}
		if issueKeyBefore(a.base.issue, b.base.issue) {
			return -1
		}
		if issueKeyBefore(b.base.issue, a.base.issue) {
			return 1
		}
		return 0
	})
	order := make([]IssueState, len(candidates))
	for i, position := range positions {
		order[i] = candidates[position].state
	}
	return order, true
}

// goesFirst says whether the candidate at i takes a slot before the one at next: one that no
// candidate left stands above goes first, and a tie falls to the own base ranks. One rank
// standing above another is a strict order, so a candidate with none above it is always left;
// reading the base ranks where none is leaves the line whole rather than short.
func goesFirst(candidates []rankCandidate, count []int, i, next int) bool {
	if free := count[i] == 0; free != (count[next] == 0) {
		return free
	}
	switch compareRanks(candidates[i].base, candidates[next].base) {
	case ranksHigher:
		return true
	case ranksBelow:
		return false
	}
	return issueKeyBefore(candidates[i].base.issue, candidates[next].base.issue)
}

// issueKeyBefore orders two issue keys: by the number after the last "-" where both keys carry
// one name before it, and by the whole key in byte order otherwise.
func issueKeyBefore(a, b string) bool {
	left := strings.LastIndexByte(a, '-')
	right := strings.LastIndexByte(b, '-')
	if left >= 0 && right >= 0 && a[:left] == b[:right] {
		first, firstErr := strconv.Atoi(a[left+1:])
		second, secondErr := strconv.Atoi(b[right+1:])
		if firstErr == nil && secondErr == nil && first != second {
			return first < second
		}
	}
	return a < b
}

// deliveryRankRule is the order the delivery rank decision puts the line in, under the setting
// the rule names: each band holds the work that came back first, oldest first, and then the
// new starts by their effective ranks.
type deliveryRankRule struct{ setting rankSetting }

// Order answers line in that order.
func (r deliveryRankRule) Order(line []IssueState) []IssueState {
	// The work that came back stands by the moment it came back, which is no delivery rank;
	// the new starts stand by their ranks below, whatever order they are read in.
	ordered := recordedOrder(line)
	returned := make([][]IssueState, bandCount)
	starting := make([][]rankCandidate, bandCount)
	for _, state := range ordered {
		candidate := r.candidate(state)
		place := bandOf(r.setting, candidate.effective)
		if state.Returned {
			returned[place] = append(returned[place], state)
			continue
		}
		starting[place] = append(starting[place], candidate)
	}
	out := make([]IssueState, 0, len(ordered))
	for place := range bandCount {
		out = append(out, returned[place]...)
		out = append(out, startOrder(starting[place])...)
	}
	return out
}

// candidate is the issue's own base rank and its effective ranks.
func (r deliveryRankRule) candidate(state IssueState) rankCandidate {
	base := r.base(state, state.Project)
	if len(state.Blocking) == 0 {
		// An issue whose start nothing waits on stands by its own rank alone.
		return rankCandidate{state: state, base: base, effective: []rankBase{base}}
	}
	return rankCandidate{
		state:     state,
		base:      base,
		effective: r.effective(state, state.Project, map[string]bool{state.Key: true}),
	}
}

// effective is the ranks the issue stands by: its own, and the ranks of each unfinished issue
// whose start waits on it, through every link of the chain. own is the project of the issue
// the line reads, and seen the issues already read on its chain, so a link that comes back on
// itself and a chain that reaches one issue twice each read it once.
func (r deliveryRankRule) effective(state IssueState, own string, seen map[string]bool) []rankBase {
	if len(state.Blocking) == 0 {
		return []rankBase{r.base(state, own)}
	}
	ranks := map[string]rankBase{state.Key: r.base(state, own)}
	for _, waiter := range state.Blocking {
		if seen[waiter.Key] {
			continue
		}
		seen[waiter.Key] = true
		for _, rank := range r.effective(waiter, own, seen) {
			ranks[rank.issue] = rank
		}
	}
	if len(ranks) == 1 {
		return []rankBase{ranks[state.Key]}
	}
	// The ranks stand by their issues before they are read, so a window gives one line
	// whatever order its links were read in.
	taken := slices.SortedFunc(maps.Values(ranks), func(a, b rankBase) int { return strings.Compare(a.issue, b.issue) })
	return normalizeRanks(taken)
}

// base is the issue's own rank under the setting its project ranks by: the rule's setting for
// the project whose line this is, and priority first for another project, which is the setting
// of a project that never set one (the delivery rank setting's spec, version 8). A window
// records no project's setting, so the simulator reads another project's that way.
func (r deliveryRankRule) base(state IssueState, own string) rankBase {
	setting := r.setting
	if state.Project != own {
		setting = priorityFirstSetting
	}
	return rankBase{
		issue:    state.Key,
		project:  state.Project,
		setting:  setting,
		priority: band(state.Priority),
		board:    state.Rank,
	}
}

func init() {
	mustRegister(Priority, Rule[PriorityRule]{
		Name: "delivery-rank",
		Doc:  "the delivery rank decision: priority first, then each issue's own board place, a prerequisite at the rank of the work it blocks",
		New:  func(Params) (PriorityRule, error) { return deliveryRankRule{setting: priorityFirstSetting}, nil },
	})
	mustRegister(Priority, Rule[PriorityRule]{
		Name: "board-rank-alone",
		Doc:  "the delivery rank decision with board rank alone: one band by each issue's own board place, apart from priority",
		New:  func(Params) (PriorityRule, error) { return deliveryRankRule{setting: boardRankAloneSetting}, nil },
	})
}
