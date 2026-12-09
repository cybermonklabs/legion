package windowjudge

import (
	"cmp"
	"math"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// The one rank of R1 and R19, written again from the spec's text for the rule judge, and the facts
// of stacks it reads (R7). R1: "A pull request's delivery rank is its Dispatch issue's own board
// rank, one order across all projects ... A pull request with no Dispatch issue ranks lowest." R19:
// "Every project ranks by board rank alone, one order across projects ... An unfinished start
// prerequisite (blocked_by) ranks at least as high as each issue that it blocks." It is the model's
// compareRankIn under RANK_RULE and its effectiveRanksWith, over facts the snapshot and the record
// hold rather than the model's fixed board and creation maps.

// ownRank is an issue's own place in the delivery order as the snapshot reads it: whether the pull
// request has an issue at all, the issue, its project, its resolved priority and its board rank.
// Priority is no part of the spec's rank; only the old rank of a base without BoardFirst reads it.
type ownRank struct {
	hasIssue bool
	issue    string
	project  string
	priority *int
	board    string
}

// order is how one own rank stands against another under one rank rule.
type order int8

const (
	// orderOpen: two issues at one board place, which only their creation times would order.
	orderOpen order = iota
	orderAbove
	orderBelow
	orderEqual
)

// ranker is one rank rule: the spec's one rank (oneRank, every feature of RankBase), or a base's
// reconstruction of the evaluator's old rank, the spec's without the features base lacks.
type ranker struct{ base RankBase }

// oneRank is the spec's rank: R1's one board order across projects with R19's blocked_by raise.
var oneRank = ranker{base: RankBase{CrossProject: true, BoardFirst: true, TieBreak: true, BlockedBy: true}}

// with is r with the feature whose absence c names.
func (r ranker) with(c Cause) ranker { return ranker{base: r.base.with(c, true)} }

// compare orders a against b. Under the spec: a pull request with no Dispatch issue ranks lowest,
// and two with none rank equal; else the issues' board ranks, one order across every project,
// compared as bytes, the smaller above, whatever their priorities and projects; at one board place
// two pull requests of one issue rank equal, and two issues are ordered by creation time, which the
// record does not hold (orderOpen). A rule without BoardFirst orders by priority first, P0 above P3
// above none; one without CrossProject ranks two projects' issues equal where board rank would
// decide; one without TieBreak ranks two issues at one board place equal.
func (r ranker) compare(a, b ownRank) order {
	switch {
	case !a.hasIssue && !b.hasIssue:
		return orderEqual
	case !a.hasIssue:
		return orderBelow
	case !b.hasIssue:
		return orderAbove
	}
	if !r.base.BoardFirst {
		if pa, pb := priorityPlace(a), priorityPlace(b); pa != pb {
			if pa < pb {
				return orderAbove
			}
			return orderBelow
		}
	}
	switch {
	case !r.base.CrossProject && a.project != b.project:
		return orderEqual
	case a.board < b.board:
		return orderAbove
	case a.board > b.board:
		return orderBelow
	case a.issue == b.issue, !r.base.TieBreak:
		return orderEqual
	}
	return orderOpen
}

// priorityPlace is where an issue's priority sorts under a priority-first rank: by its number, and
// after every number where it has none.
func priorityPlace(r ownRank) int {
	if r.priority == nil {
		return math.MaxInt
	}
	return *r.priority
}

// above is whether a is strictly above b under r: maybe where only a creation time would say.
func (r ranker) above(a, b ownRank) tri {
	switch r.compare(a, b) {
	case orderAbove:
		return yes
	case orderOpen:
		return maybe
	}
	return no
}

// aboveAll is whether one rank of ups is strictly above every rank of downs under r (the model's
// rankedAboveAll), with the gap of a creation time where only one would say.
func aboveAll(r ranker, ups, downs []ownRank) (tri, string) {
	result := no
	for _, u := range ups {
		all := yes
		for _, d := range downs {
			all = all.and(r.above(u, d))
		}
		result = result.or(all)
	}
	if result == maybe {
		return maybe, gapCreation
	}
	return result, ""
}

// ownRankOf is p's issue's own rank (R1): the issue Dispatch's attribution names (IssueKey), and no
// issue where a read decided the pull request names none (CheckedAt), which ranks lowest. A link a
// change still owes a read (LinkReadOwed), a link no read decided, and an issue the snapshot does not
// hold are not read (R8), never no issue.
func (s *scene) ownRankOf(p bridge.SnapshotPullRequest) (ownRank, string) {
	switch {
	case p.LinkReadOwed:
		return ownRank{}, gapLink
	case p.IssueKey == "" && p.CheckedAt == nil:
		return ownRank{}, gapLink
	case p.IssueKey == "":
		return ownRank{}, ""
	}
	facts, held := s.in.Snapshot.Issues[p.IssueKey]
	if !held {
		return ownRank{}, gapIssue
	}
	return ownRank{hasIssue: true, issue: p.IssueKey, project: facts.Project, priority: facts.Priority, board: facts.Rank}, ""
}

// issueRanks is the ranks pull request n of the snapshot counts at by its issue under r (the
// model's effectiveRanksWith, but for a stack's inheritance), found once per scene and rule:
// its issue's own rank and, under a rule with BlockedBy, the own rank of every issue its issue is
// an unfinished start prerequisite of (Record.BlockedBy), and so on transitively, since such a
// prerequisite ranks at least as high as each issue it blocks. A finished prerequisite is in no
// blocked_by link the record lists, so it takes and passes on nothing. A pull request with no
// issue has its own rank alone. It answers the gap instead where a fact it needs was not read: n's
// issue link or issue (R8), the record's blocked_by links, an issue of the walk whose status as a
// blocker is not read (Record.UnreadBlockers), whose raise is then unknown, or an issue n's issue
// blocks that the snapshot does not hold.
func (s *scene) issueRanks(r ranker, n int) ([]ownRank, string) {
	key := rankKey{base: r.base, n: n}
	if f, held := s.ranks[key]; held {
		return f.ranks, f.gap
	}
	ranks, gap := s.walkRanks(r, s.pulls[n])
	s.ranks[key] = rankFact{ranks: ranks, gap: gap}
	return ranks, gap
}

// rankKey names one pull request's ranks under one rule; rankFact is the ranks, or the gap that
// left them unread, kept once per scene.
type (
	rankKey struct {
		base RankBase
		n    int
	}
	rankFact struct {
		ranks []ownRank
		gap   string
	}
)

// walkRanks is issueRanks of p, found anew.
func (s *scene) walkRanks(r ranker, p bridge.SnapshotPullRequest) ([]ownRank, string) {
	own, gap := s.ownRankOf(p)
	if gap != "" {
		return nil, gap
	}
	ranks := []ownRank{own}
	if !own.hasIssue || !r.base.BlockedBy {
		return ranks, ""
	}
	if !s.in.Record.BlockedByRead {
		return nil, gapBlockedBy
	}
	seen := map[string]bool{own.issue: true}
	for next := []string{own.issue}; len(next) > 0; {
		issue := next[0]
		next = next[1:]
		if s.in.Record.UnreadBlockers[issue] {
			return nil, gapBlockedBy
		}
		for _, blocked := range s.blocks[issue] {
			if seen[blocked] {
				continue
			}
			seen[blocked] = true
			facts, held := s.in.Snapshot.Issues[blocked]
			if !held {
				return nil, gapBlockedIssue
			}
			ranks = append(ranks, ownRank{hasIssue: true, issue: blocked, project: facts.Project, priority: facts.Priority, board: facts.Rank})
			next = append(next, blocked)
		}
	}
	return ranks, ""
}

// ranksOf is the ranks the pull requests ns count at by their issues under r (issueRanks), and the
// gap of the first that is not in the snapshot or whose ranks were not read.
func (s *scene) ranksOf(r ranker, ns []int) ([]ownRank, string) {
	var ranks []ownRank
	for _, n := range ns {
		if _, held := s.pulls[n]; !held {
			return nil, gapNotInSnapshot
		}
		got, gap := s.issueRanks(r, n)
		if gap != "" {
			return nil, gap
		}
		ranks = append(ranks, got...)
	}
	return ranks, ""
}

// reachOf is every rank a pull request of the snapshot counts at by its issue under r
// (issueRanks), found once per scene and rule, or the gap of the first, in number order, whose
// ranks were not read.
func (s *scene) reachOf(r ranker) ([]ownRank, string) {
	if f, held := s.reach[r.base]; held {
		return f.ranks, f.gap
	}
	var reach []ownRank
	gap := ""
	for _, o := range s.numbers {
		ranks, g := s.issueRanks(r, o)
		if g != "" {
			reach, gap = nil, g
			break
		}
		reach = append(reach, ranks...)
	}
	s.reach[r.base] = rankFact{ranks: reach, gap: gap}
	return reach, gap
}

// rankedAbove is whether pull request q ranks strictly above pull request n by effective rank under
// r (the model's rankedAbove): one rank q counts at is above every rank n counts at.
func (s *scene) rankedAbove(r ranker, q, n int) (tri, string) {
	return s.setAbove(r, []int{q}, []int{n})
}

// setAbove is whether one rank that a pull request of upper counts at is strictly above every rank
// each pull request of lower counts at, by effective rank under r. A rank fact that was not read
// leaves it open with that fact's gap: a pull request not in the snapshot, or a rank its issue gives
// (ranksOf). Where every pull request of upper and lower lands alone (aloneOf), its effective ranks
// are the ranks of its issue, and setAbove compares them (aboveAll). A layer of a stack also inherits
// the rank of its ready upper layers (R7), which this judge does not derive; where one of them may be
// a layer, setAbove answers inheritBound, which is no or open, never yes.
func (s *scene) setAbove(r ranker, upper, lower []int) (tri, string) {
	ups, gap := s.ranksOf(r, upper)
	if gap != "" {
		return maybe, gap
	}
	downs, gap := s.ranksOf(r, lower)
	if gap != "" {
		return maybe, gap
	}
	stack := ""
	for _, ns := range [][]int{upper, lower} {
		for _, n := range ns {
			if alone, gap := s.aloneOf(n); alone != yes && stack == "" {
				stack = gap
			}
		}
	}
	if stack == "" {
		return aboveAll(r, ups, downs)
	}
	return s.inheritBound(r, lower, stack)
}

// inheritBound is setAbove where only whether a pull request lands alone leaves it open, stack its
// gap. Each upper layer a layer may inherit a rank from is an open pull request of the snapshot (the
// snapshot's pull requests are every open pull request the window reads), and it passes on only the
// ranks it counts at itself, so every rank a pull request may count at is a rank that some pull
// request of the snapshot counts at by its issue (issueRanks). A pull request of lower counts at its
// own rank whatever it inherits. So where, for one pull request of lower, no rank a pull request of
// the snapshot counts at by its issue is strictly above its own rank under r, no pull request ranks
// strictly above every rank it counts at: no. It is computed under the r the caller judges by, never
// under the spec's rank alone. Otherwise it stays open: with the gap of a pull request of the
// snapshot whose ranks were not read; with gapCreation where only a creation time would say whether
// such a rank is above; and with stack where one is above, which only the stack would settle. It never
// answers yes, since a pull request of lower may inherit a rank above every rank of upper.
func (s *scene) inheritBound(r ranker, lower []int, stack string) (tri, string) {
	reach, gap := s.reachOf(r)
	if gap != "" {
		return maybe, gap
	}
	gap = stack
	for _, n := range lower {
		// ranksOf read n's own rank before inheritBound is asked.
		own, _ := s.ownRankOf(s.pulls[n])
		above := no
		for _, u := range reach {
			above = above.or(r.above(u, own))
		}
		switch above {
		case no:
			return no, ""
		case maybe:
			gap = gapCreation
		}
	}
	return maybe, gap
}

// aloneFact is aloneOf's answer for one pull request, kept once per scene.
type aloneFact struct {
	alone tri
	gap   string
}

// aloneOf is whether pull request n lands alone on the default branch: based on it, in no GitHub
// stack as read now, and with no open pull request based on its head branch. Such a pull request is a
// stack of one: it inherits no rank (R7), and its change is asked of a holder with nothing below it.
// It is no where n is a layer of a stack, with gapStack, and maybe where a fact that says which is not
// read: the default branch, n's base branch, n's head branch while another pull request is based on a
// branch other than the default branch, or another pull request's base branch. The snapshot's pull
// requests are every open pull request the window reads.
func (s *scene) aloneOf(n int) (tri, string) {
	if f, held := s.alone[n]; held {
		return f.alone, f.gap
	}
	alone, gap := s.findAlone(n)
	s.alone[n] = aloneFact{alone: alone, gap: gap}
	return alone, gap
}

func (s *scene) findAlone(n int) (tri, string) {
	p, held := s.pulls[n]
	main := s.in.Snapshot.DefaultBranch
	switch {
	case !held:
		return maybe, gapNotInSnapshot
	case main == "":
		return maybe, gapDefaultBranch
	case p.BaseRef == "" || stateUnread(p.PullRequest):
		return maybe, gapBaseBranch
	case p.BaseRef != main, stackRead(p.PullRequest) && p.Stack != nil:
		return no, gapStack
	}
	for _, u := range s.numbers {
		o := s.pulls[u]
		switch {
		case u == n:
		case o.BaseRef == "" || stateUnread(o.PullRequest):
			return maybe, gapBaseBranch
		case o.BaseRef == main:
		case p.HeadRef == "":
			return maybe, gapHeadBranch
		case o.BaseRef == p.HeadRef:
			return no, gapStack
		}
	}
	return yes, ""
}

// landsOnDefault is whether pull request q lands on the default branch: its GitHub stack's trunk as
// read now, else its base branch, where the stack read says it is in none or its base branch is the
// default branch.
func (s *scene) landsOnDefault(q int) (tri, string) {
	p, held := s.pulls[q]
	main := s.in.Snapshot.DefaultBranch
	switch {
	case !held:
		return maybe, gapNotInSnapshot
	case main == "":
		return maybe, gapDefaultBranch
	case stackRead(p.PullRequest) && p.Stack != nil:
		return triOf(p.Stack.Trunk == main), ""
	case p.BaseRef == "" || stateUnread(p.PullRequest):
		return maybe, gapBaseBranch
	case p.BaseRef == main:
		return yes, ""
	case stackRead(p.PullRequest):
		return no, ""
	}
	return maybe, gapStackRead
}

// trunkRead is whether the window has established pull request n's trunk, the branch its stack lands
// on. R7: "A failed stack read does not establish a trunk for a pull request based on another
// branch." It is established where n's GitHub stack was read now, or where its base branch was read
// and is the default branch, which the snapshot reads; it is not where n's base branch was not read.
func (s *scene) trunkRead(n int) bool {
	p := s.pulls[n]
	main := s.in.Snapshot.DefaultBranch
	return stackRead(p.PullRequest) || main != "" && p.BaseRef == main
}

// sameStack is whether pull requests a and b are layers of one stack (R7; the model's oneStack): one
// GitHub stack read now at both, or one's chain of base branches reaches the other, a broken chain's
// layers included. It is no where both are based on the default branch, so neither is a layer on the
// other, or where both chains are known to their ends and neither reaches the other, and maybe where
// a fact that says which is not read.
func (s *scene) sameStack(a, b int) (tri, string) {
	pa, pb := s.pulls[a], s.pulls[b]
	if stackRead(pa.PullRequest) && stackRead(pb.PullRequest) && pa.Stack != nil && pb.Stack != nil && pa.Stack.Number == pb.Stack.Number {
		return yes, ""
	}
	belowA, wholeA, _ := s.chainBelow(a)
	belowB, wholeB, _ := s.chainBelow(b)
	if belowA[b] || belowB[a] {
		return yes, ""
	}
	main := s.in.Snapshot.DefaultBranch
	if main != "" && pa.BaseRef == main && pb.BaseRef == main && !stateUnread(pa.PullRequest) && !stateUnread(pb.PullRequest) {
		return no, ""
	}
	if wholeA && wholeB {
		return no, ""
	}
	return maybe, gapStackRead
}

// stackMates is whether pull requests a and b are layers of one stack by facts read now (R7; the
// model's stackMates): one GitHub stack read now at both, or one's validated run (validRun) lands the
// other. A stack that was not read gives no stack mate by facts read now, so where only branches relate
// them (sameStack), or a fact that says which is not read, it is open; where facts keep them apart, no.
func (s *scene) stackMates(a, b int) (tri, string) {
	pa, pb := s.pulls[a], s.pulls[b]
	if stackRead(pa.PullRequest) && stackRead(pb.PullRequest) && pa.Stack != nil && pb.Stack != nil && *pa.Stack == *pb.Stack {
		return yes, ""
	}
	if s.validRun(a)[b] || s.validRun(b)[a] {
		return yes, ""
	}
	if same, gap := s.sameStack(a, b); same != no {
		return maybe, cmp.Or(gap, gapStackRead)
	}
	return no, ""
}

// validRun is the layers of u's landing run where its stack shows it now (the model's stackRunValid,
// the evaluator's stackRun): u's chain of base branches down to the default branch, of u alone, or of
// several layers where u's GitHub stack was read now and no layer of the chain was read now in another
// stack; nil otherwise.
func (s *scene) validRun(u int) map[int]bool {
	p, held := s.pulls[u]
	below, _, landed := s.chainBelow(u)
	if !held || !landed {
		return nil
	}
	if len(below) > 0 {
		if !stackRead(p.PullRequest) || p.Stack == nil {
			return nil
		}
		for x := range below {
			if o := s.pulls[x]; stackRead(o.PullRequest) && o.Stack != nil && *o.Stack != *p.Stack {
				return nil
			}
		}
	}
	below[u] = true
	return below
}

// chainBelow is the layers below pull request n by base branch: the open pull request heading n's
// base branch, the one heading that one's, and so on down. whole is whether the chain is known to its
// end: each step's base branch is read, and the last is the default branch, or a branch no open pull
// request heads while every head branch is known and none is ambiguous; landed is whether that end is
// the default branch.
func (s *scene) chainBelow(n int) (below map[int]bool, whole, landed bool) {
	below = map[int]bool{}
	main := s.in.Snapshot.DefaultBranch
	at, held := s.pulls[n]
	if !held {
		return below, false, false
	}
	for {
		switch {
		case main == "" || at.BaseRef == "" || stateUnread(at.PullRequest):
			return below, false, false
		case at.BaseRef == main:
			return below, true, true
		}
		next, held := s.byHeadRef[at.BaseRef]
		switch {
		case !held:
			return below, s.refsKnown && !s.ambiguous[at.BaseRef], false
		case next == n || below[next]:
			return below, false, false
		}
		below[next] = true
		at = s.pulls[next]
	}
}
