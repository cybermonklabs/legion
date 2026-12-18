package sim

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"
)

// This file holds independent reference rules for the daemon's delivery-rank decisions.
// The historical deliveryRankRule preserves the project-specific settings; sharedRankRule
// models the live total order across projects. Neither calls Dispatch's ranking helpers.
//
// The historical delivery rank setting's spec, version 8, states the order below. Each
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
	// rank stands, so no pair of the input is read twice. best is the place of each project's
	// best rank, the projects in the order they first come.
	type projectBest struct {
		project string
		at      int
	}
	best := make([]projectBest, 0, 4)
	bestOf := func(project string) int {
		return slices.IndexFunc(best, func(each projectBest) bool { return each.project == project })
	}
	bestPriority := noPriority
	for i, rank := range ranks {
		if rank.setting == priorityFirstSetting {
			bestPriority = min(bestPriority, rank.priority)
		}
		if at := bestOf(rank.project); at < 0 {
			best = append(best, projectBest{project: rank.project, at: i})
		} else if compareRanks(rank, ranks[best[at].at]) == ranksHigher {
			best[at].at = i
		}
	}
	effective := make([]rankBase, 0, len(best))
	for i, rank := range ranks {
		if best[bestOf(rank.project)].at == i && (rank.setting != priorityFirstSetting || rank.priority == bestPriority) {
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

// rankCandidate is one new start a band orders: the issue, in the line the rule orders, its own
// base rank, its effective ranks, and its key as two keys order (keyOrder).
type rankCandidate struct {
	state     *IssueState
	base      rankBase
	effective []rankBase
	key       keyOrder
}

// startOrder appends to out the order a band's new starts take a slot in: next is a candidate
// that no candidate left stands above, and where more than one can go next, the one with the
// highest own base rank goes first and then the one with the lower issue key. It works in the
// buffers of scratch.
func startOrder(out []IssueState, candidates []rankCandidate, scratch *rankScratch) []IssueState {
	if order, comparable := singleProjectStarts(out, candidates, scratch); comparable {
		return order
	}
	// above holds, from words places on for each candidate, the set of the candidates it
	// stands above, and count how many candidates left stand above each.
	words := (len(candidates) + 63) / 64
	above := slices.Grow(scratch.above[:0], len(candidates)*words)[:len(candidates)*words]
	clear(above)
	count := slices.Grow(scratch.count[:0], len(candidates))[:len(candidates)]
	clear(count)
	scratch.above, scratch.count = above, count
	for i := range candidates {
		for j := i + 1; j < len(candidates); j++ {
			switch candidates[j].stands(&candidates[i]) {
			case ranksHigher:
				above[j*words+i>>6] |= 1 << (i & 63)
				count[i]++
			case ranksBelow:
				above[i*words+j>>6] |= 1 << (j & 63)
				count[j]++
			}
		}
	}
	// free is each candidate no candidate left stands above, in the order of candidates: a
	// candidate with none above it goes before one with some (goesFirst), so the walk that
	// picks the next one reads these alone, and reads every candidate left only where none is
	// free. Taken stands at -1 for a candidate the order already holds.
	free := scratch.free[:0]
	for i, left := range count {
		if left == 0 {
			free = append(free, i)
		}
	}
	for range candidates {
		next, at := -1, -1
		if len(free) > 0 {
			for place, i := range free {
				if next < 0 || goesFirst(candidates, count, i, next) {
					next, at = i, place
				}
			}
			free = slices.Delete(free, at, at+1)
		} else {
			for i, left := range count {
				if left >= 0 && (next < 0 || goesFirst(candidates, count, i, next)) {
					next = i
				}
			}
		}
		out = append(out, *candidates[next].state)
		count[next] = -1
		for word, lowers := range above[next*words : (next+1)*words] {
			for ; lowers != 0; lowers &= lowers - 1 {
				lower := word<<6 | bits.TrailingZeros64(lowers)
				if count[lower]--; count[lower] == 0 {
					place, _ := slices.BinarySearch(free, lower)
					free = slices.Insert(free, place, lower)
				}
			}
		}
	}
	scratch.free = free
	return out
}

// stands is how the candidate's effective ranks stand against other's, of a pair whose ranks
// read one way at most: ranksHigher where one of its ranks stands above every rank of other's,
// ranksBelow where one of other's stands above every one of its own, and noOrder where neither
// does (ranksAbove). Two single ranks compare once, since compareRanks reads a pair one way
// round as it reads it the other way round, reversed.
func (c *rankCandidate) stands(other *rankCandidate) rankOrder {
	if len(c.effective) == 1 && len(other.effective) == 1 {
		if order := compareRanks(c.effective[0], other.effective[0]); order == ranksHigher || order == ranksBelow {
			return order
		}
		return noOrder
	}
	switch {
	case ranksAbove(other.effective, c.effective):
		return ranksBelow
	case ranksAbove(c.effective, other.effective):
		return ranksHigher
	}
	return noOrder
}

// singleProjectStarts orders a band whose effective ranks and own ranks all belong to one
// project under one setting. Each effective set then holds one rank and all those ranks
// compare: the dependency graph is a total order of effective ranks, with each tie ordered by
// own rank and issue key. Sorting that order gives the same choices as startOrder's graph walk
// without comparing every pair. Mixed projects keep the graph walk because their ranks can
// have no order against one another.
func singleProjectStarts(out []IssueState, candidates []rankCandidate, scratch *rankScratch) ([]IssueState, bool) {
	if len(candidates) == 0 {
		return out, true
	}
	first := candidates[0].base
	for _, candidate := range candidates {
		if len(candidate.effective) != 1 || candidate.base.project != first.project ||
			candidate.base.setting != first.setting || candidate.effective[0].project != first.project ||
			candidate.effective[0].setting != first.setting {
			return nil, false
		}
	}
	positions := scratch.positions[:0]
	for i := range candidates {
		positions = append(positions, i)
	}
	scratch.positions = positions
	slices.SortStableFunc(positions, func(i, j int) int {
		a, b := &candidates[i], &candidates[j]
		if order := compareRanks(a.effective[0], b.effective[0]); order != ranksSame {
			return int(order)
		}
		if order := compareRanks(a.base, b.base); order != ranksSame {
			return int(order)
		}
		if a.key.before(b.key) {
			return -1
		}
		if b.key.before(a.key) {
			return 1
		}
		return 0
	})
	for _, position := range positions {
		out = append(out, *candidates[position].state)
	}
	return out, true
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
	return candidates[i].key.before(candidates[next].key)
}

// keyOrder is an issue key as two keys order, read once: the place of its last "-", and the
// number after it where that reads as one.
type keyOrder struct {
	key      string
	dash     int
	number   int
	numbered bool
}

// readKey is the key as two keys order (keyOrder.before).
func readKey(key string) keyOrder {
	order := keyOrder{key: key, dash: strings.LastIndexByte(key, '-')}
	if order.dash >= 0 {
		number, err := strconv.Atoi(key[order.dash+1:])
		order.number, order.numbered = number, err == nil
	}
	return order
}

// before orders two issue keys: by the number after the last "-" where both keys carry one
// name before it, and by the whole key in byte order otherwise.
func (k keyOrder) before(other keyOrder) bool {
	if k.dash >= 0 && other.dash >= 0 && k.key[:k.dash] == other.key[:other.dash] &&
		k.numbered && other.numbered && k.number != other.number {
		return k.number < other.number
	}
	return k.key < other.key
}

// deliveryRankRule is the order the delivery rank decision puts the line in, under the setting
// the rule names: each band holds the work that came back first, oldest first, and then the
// new starts by their effective ranks. scratch is the buffers its orderings reuse.
type deliveryRankRule struct {
	setting rankSetting
	scratch *rankScratch
}

// rankScratch is what one rule's orderings of a line reuse from one line to the next, none of
// which an order it answers holds: the work that came back and the new starts of each band,
// the own rank of each issue, and the buffers of startOrder.
type rankScratch struct {
	returned  [][]*IssueState
	starting  [][]rankCandidate
	own       []rankBase
	above     []uint64
	count     []int
	free      []int
	positions []int
}

// Order answers line in that order.
func (r deliveryRankRule) Order(line []IssueState) []IssueState {
	// The work that came back stands by the moment it came back, which is no delivery rank;
	// the new starts stand by their ranks below, whatever order they are read in.
	ordered := recordedOrder(line)
	scratch := r.scratch
	if len(scratch.returned) != bandCount {
		scratch.returned, scratch.starting = make([][]*IssueState, bandCount), make([][]rankCandidate, bandCount)
	}
	returned, starting := scratch.returned, scratch.starting
	for place := range bandCount {
		returned[place], starting[place] = returned[place][:0], starting[place][:0]
	}
	// own holds each issue's own rank, which is the whole effective rank of an issue whose
	// start nothing waits on.
	own := slices.Grow(scratch.own[:0], len(ordered))[:len(ordered)]
	scratch.own = own
	for i := range ordered {
		state := &ordered[i]
		candidate := r.candidate(state, own[i:i+1:i+1])
		place := bandOf(r.setting, candidate.effective)
		if state.Returned {
			returned[place] = append(returned[place], state)
			continue
		}
		candidate.key = readKey(state.Key)
		starting[place] = append(starting[place], candidate)
	}
	out := make([]IssueState, 0, len(ordered))
	for place := range bandCount {
		for _, state := range returned[place] {
			out = append(out, *state)
		}
		out = startOrder(out, starting[place], scratch)
	}
	return out
}

// candidate is the issue's own base rank and its effective ranks, the base rank written in own,
// a slice of one rank, which is the effective rank of an issue whose start nothing waits on.
func (r deliveryRankRule) candidate(state *IssueState, own []rankBase) rankCandidate {
	base := r.base(state, state.Project)
	if len(state.Blocking) == 0 {
		// An issue whose start nothing waits on stands by its own rank alone.
		own[0] = base
		return rankCandidate{state: state, base: base, effective: own}
	}
	seen := []string{state.Key}
	return rankCandidate{
		state:     state,
		base:      base,
		effective: r.effective(state, state.Project, &seen),
	}
}

// effective is the ranks the issue stands by: its own, and the ranks of each unfinished issue
// whose start waits on it, through every link of the chain. own is the project of the issue
// the line reads, and seen the issues already read on its chain, so a link that comes back on
// itself and a chain that reaches one issue twice each read it once. The ranks are held by
// their issues, a later rank of an issue in place of the one before, as a set of them by issue
// holds them.
func (r deliveryRankRule) effective(state *IssueState, own string, seen *[]string) []rankBase {
	if len(state.Blocking) == 0 {
		return []rankBase{r.base(state, own)}
	}
	ranks := []rankBase{r.base(state, own)}
	for i := range state.Blocking {
		waiter := &state.Blocking[i]
		if slices.Contains(*seen, waiter.Key) {
			continue
		}
		*seen = append(*seen, waiter.Key)
		for _, rank := range r.effective(waiter, own, seen) {
			if at := slices.IndexFunc(ranks, func(held rankBase) bool { return held.issue == rank.issue }); at >= 0 {
				ranks[at] = rank
			} else {
				ranks = append(ranks, rank)
			}
		}
	}
	if len(ranks) == 1 {
		return ranks
	}
	// The ranks stand by their issues before they are read, so a window gives one line
	// whatever order its links were read in.
	slices.SortFunc(ranks, func(a, b rankBase) int { return strings.Compare(a.issue, b.issue) })
	return normalizeRanks(ranks)
}

// base is the issue's own rank under the setting its project ranks by: the rule's setting for
// the project whose line this is, and priority first for another project, which is the setting
// of a project that never set one (the delivery rank setting's spec, version 8). A window
// records no project's setting, so the simulator reads another project's that way.
func (r deliveryRankRule) base(state *IssueState, own string) rankBase {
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

// sharedRankRule is the live board order across projects. Returned entries retain the
// daemon line's age order; continuations are restored before this order spends new capacity.
type sharedRankRule struct {
	err   error
	ranks []sharedRankCandidate
}

type sharedRankCandidate struct {
	at        int
	effective *IssueState
}

func (r *sharedRankRule) Order(line []IssueState) []IssueState {
	if r.err != nil {
		return nil
	}
	if len(line) < 2 {
		return line
	}
	ranks := slices.Grow(r.ranks[:0], len(line))[:len(line)]
	r.ranks = ranks
	for i := range line {
		ranks[i] = sharedRankCandidate{at: i, effective: &line[i]}
		if !line[i].Returned && !line[i].Permitted {
			ranks[i].effective = r.sharedEffective(&line[i])
		}
	}
	slices.SortFunc(ranks, func(a, b sharedRankCandidate) int {
		left, right := &line[a.at], &line[b.at]
		leftReturned, rightReturned := left.Returned || left.Permitted, right.Returned || right.Permitted
		if leftReturned != rightReturned {
			if leftReturned {
				return -1
			}
			return 1
		}
		if leftReturned {
			if order := left.Due.Compare(right.Due); order != 0 {
				return order
			}
			return strings.Compare(left.Key, right.Key)
		}
		if order := r.compareShared(a.effective, b.effective); order != 0 {
			return order
		}
		return r.compareShared(left, right)
	})
	if r.err != nil {
		return nil
	}
	// Apply the sorted positions in place, as orderLine does for historical orders.
	// Each pointer-rich state moves once; the index buffer is reused on the next pass.
	for i := range line {
		if ranks[i].at == i {
			continue
		}
		saved := line[i]
		for at := i; ; {
			next := ranks[at].at
			ranks[at].at = at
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

// sharedEffective follows only the unfinished links present in this pass's state. The
// lifecycle's cycle-bounded state builder supplies the transitive graph, not a rank answer.
func (r *sharedRankRule) sharedEffective(state *IssueState) *IssueState {
	best := state
	for i := range state.Blocking {
		if candidate := r.sharedEffective(&state.Blocking[i]); r.compareShared(candidate, best) < 0 {
			best = candidate
		}
	}
	return best
}

func (r *sharedRankRule) compareShared(a, b *IssueState) int {
	if a.Key == b.Key {
		return 0
	}
	if order := strings.Compare(a.Rank, b.Rank); order != 0 {
		return order
	}
	if a.Created.IsZero() || b.Created.IsZero() {
		if r.err == nil {
			r.err = fmt.Errorf("sim: missing issue creation time needed to order %s and %s at shared board rank %q", a.Key, b.Key, a.Rank)
		}
		return 0
	}
	if order := a.Created.Compare(b.Created); order != 0 {
		return order
	}
	return strings.Compare(a.Key, b.Key)
}

func init() {
	mustRegister(Priority, Rule[PriorityRule]{
		Name: lineBySharedRank,
		Doc:  "shared board bytes, creation time and key across projects, with transitive prerequisite inheritance",
		New: func(Params) (PriorityRule, error) {
			return &sharedRankRule{}, nil
		},
	})
	mustRegister(Priority, Rule[PriorityRule]{
		Name: "delivery-rank",
		Doc:  "the delivery rank decision: priority first, then each issue's own board place, a prerequisite at the rank of the work it blocks",
		New: func(Params) (PriorityRule, error) {
			return deliveryRankRule{setting: priorityFirstSetting, scratch: &rankScratch{}}, nil
		},
	})
	mustRegister(Priority, Rule[PriorityRule]{
		Name: "board-rank-alone",
		Doc:  "the delivery rank decision with board rank alone: one band by each issue's own board place, apart from priority",
		New: func(Params) (PriorityRule, error) {
			return deliveryRankRule{setting: boardRankAloneSetting, scratch: &rankScratch{}}, nil
		},
	})
}
