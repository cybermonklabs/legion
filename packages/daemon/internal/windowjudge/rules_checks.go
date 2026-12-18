package windowjudge

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// The predicates of the rule judge, one function each, named after the merge window model's
// property (tests/models/merge-window/merge_window.qnt) it states for one moment's facts, or after the
// rule's own words where the model states none (lowerWaits, capWaitsOnlyWhenFull). The model's
// holdChecked reads a post outside a give-way: during one "none of the window's holds applies, the
// cap of R26 included" (R8), so the predicates of holds and of the cap are not evaluated past the read
// gap (pastReadGap), where giveWayOnlyPastReadGap judges every verdict instead.

// capRequirement distinguishes an unknown requirement from a known absence.
func capRequirement(in bridge.SnapshotInput) tri {
	if in.RequiredChecks == nil {
		return maybe
	}
	return triOf(slices.Contains(in.RequiredChecks, windowCheck))
}

// capActive gates only cap predicates. Other holds apply while enforcement is off.
func (s *scene) capActive(rule, predicate string) bool {
	if s.in.QueueCap == 0 || s.pastReadGap(rule, predicate) {
		return false
	}
	switch capRequirement(s.in.Snapshot) {
	case maybe:
		s.unjudged(rule, predicate, gapRequiredChecks)
		return false
	case no:
		return false
	}
	return true
}

// holdersReady (R3, R2; the model's holdersReady): every conflict holder a verdict names is ready.
// R3: "A ready pull request whose merge would add a conflict to a ready pull request of higher
// delivery rank waits", so only a ready pull request holds; an entry already in the merge queue is
// ready by its queue place (R2, R25). A holder that is no pull request of the snapshot is no ready
// pull request of the window.
func (s *scene) holdersReady() {
	const rule, predicate = "R3", "holdersReady"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			for _, holder := range v.Holders {
				if _, held := s.pulls[holder.Number]; !held {
					s.broke(s.site(rule, predicate, h.Head, v.Number, holder.Number,
						fmt.Sprintf("#%d at %s is held by #%d, which is no pull request of the snapshot", v.Number, short(h.Head), holder.Number)))
					continue
				}
				switch r := s.readyOf(holder.Number); r.ready {
				case yes:
					s.check(rule, predicate)
				case maybe:
					s.unjudged(rule, predicate, r.why)
				default:
					s.broke(s.site(rule, predicate, h.Head, v.Number, holder.Number,
						fmt.Sprintf("#%d at %s is held by #%d, which is not ready: %s", v.Number, short(h.Head), holder.Number, r.why)))
				}
			}
		}
	}
}

// holdersHigher (R3, R1, R19, R6; the model's holdersHigher): a holder that is no entry of the merge
// queue ranks strictly above, by effective rank, every rank the held verdict was judged at. R3:
// "Compare effective delivery ranks. A pull request of equal or lower effective rank holds nothing
// for conflict." An entry already in the merge queue holds "whatever that entry's rank" (R25), so a
// holder whose queue place was not read at its head, which may be such an entry, leaves a hold that
// its rank does not justify open (gapQueuePlace).
func (s *scene) holdersHigher() {
	const rule, predicate = "R3", "holdersHigher"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		members := numbersOf(h)
		for _, v := range h.PullRequests {
			for _, holder := range v.Holders {
				q, held := s.pulls[holder.Number]
				switch {
				case !held:
					s.unjudged(rule, predicate, gapNotInSnapshot)
					continue
				case queuedAndRead(q.PullRequest):
					s.check(rule, predicate)
					continue
				}
				n, by := v.Number, holder.Number
				line := fmt.Sprintf("#%d at %s is held by #%d, which does not rank above it by effective delivery rank", n, short(h.Head), by)
				s.judgeRanked(s.site(rule, predicate, h.Head, n, by, line), func(r ranker) (tri, string) {
					below, gap := s.judgedBelow(r, members, n, by)
					if below == no && queuePlaceUnread(q.PullRequest) {
						return maybe, gapQueuePlace
					}
					return below, gap
				})
			}
		}
	}
}

// judgedBelow is whether q ranks strictly above, under r, every effective rank of a pull request the
// verdict of n, at the head of members, was judged for (the model's holderHigherIn and judgedFor): n
// itself where it keeps its own verdict or no pull request at the head is ready (R6: "When none at
// the head is ready, each keeps its own verdict"), and else one of the head's top ready pull
// requests (R6: "judged once, at the rank of the highest-ranked ready pull request at that head").
// A head n alone holds is judged at n's own rank whichever applies, since n is then the head's only
// top ready pull request where it is ready, so its readiness is not read. At a head several pull
// requests share, where the facts leave open which applies, both must agree.
func (s *scene) judgedBelow(r ranker, members []int, n, q int) (tri, string) {
	own := func() (tri, string) { return s.rankedAbove(r, q, n) }
	if len(members) == 1 && members[0] == n {
		return own()
	}
	keeps, keepsGap := s.keepsOwn(n)
	if keeps == yes {
		return own()
	}
	none, noneGap := s.noneReady(members)
	if none == yes {
		return own()
	}
	atTops := func() (tri, string) {
		tops, gap := s.tops(r, members)
		if gap != "" {
			return maybe, gap
		}
		result, resultGap := no, ""
		for _, m := range tops {
			above, aboveGap := s.rankedAbove(r, q, m)
			if above == maybe && resultGap == "" {
				resultGap = aboveGap
			}
			result = result.or(above)
		}
		if result != maybe {
			resultGap = ""
		}
		return result, resultGap
	}
	if keeps == no && none == no {
		return atTops()
	}
	a, aGap := own()
	b, bGap := atTops()
	if a == b && a != maybe {
		return a, ""
	}
	return maybe, cmp.Or(keepsGap, noneGap, aGap, bGap)
}

// holdersConflict (R3, R25; the model's holdersConflict): a holder receives a conflict from the held
// change. The conflict is the directional answer to R3's question for the change of the holder's
// layer, at the held head, against the holder's head (conflicts). A layer of a stack lands on the
// layers below it (R7), which this judge does not walk (gapStack).
func (s *scene) holdersConflict() {
	const rule, predicate = "R3", "holdersConflict"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			for _, holder := range v.Holders {
				layer := holder.Layer
				if layer == 0 {
					layer = v.Number
				}
				q, heldQ := s.pulls[holder.Number]
				x, heldX := s.pulls[layer]
				switch {
				case !heldQ || !heldX:
					s.unjudged(rule, predicate, gapNotInSnapshot)
					continue
				case x.Head != h.Head:
					s.unjudged(rule, predicate, gapStack)
					continue
				}
				if alone, gap := s.aloneOf(layer); alone != yes {
					s.unjudged(rule, predicate, gap)
					continue
				}
				switch got, gap := s.conflicts(h.Head, q.Head); got {
				case yes:
					s.check(rule, predicate)
				case maybe:
					s.unjudged(rule, predicate, gap)
				default:
					s.broke(s.site(rule, predicate, h.Head, v.Number, holder.Number,
						fmt.Sprintf("#%d at %s is held by #%d, but the change at %s, landed on the base %s, adds no conflict to #%d's head %s",
							v.Number, short(h.Head), holder.Number, short(h.Head), short(s.in.Snapshot.BaseSHA), holder.Number, short(q.Head))))
				}
			}
		}
	}
}

// conflicts is the directional answer to R3's question: does landing head on the snapshot's base,
// with nothing landed below it (Below ""), add a conflict to protected (Answers, by ConflictKeyOf
// at the base). It is yes for a conflict, no for a clean answer or an answer that head's change
// conflicts with the base itself, and maybe where the base is not read, no answer was given, or the
// answer is an error. A layer of a stack lands on the layers below it, a question with another Below
// that this judge does not ask.
func (s *scene) conflicts(head, protected string) (tri, string) {
	base := s.in.Snapshot.BaseSHA
	if base == "" {
		return maybe, gapBase
	}
	answer, held := s.in.Answers[bridge.ConflictKeyOf(base, bridge.Question{Below: "", Head: head, Protected: protected})]
	switch {
	case !held:
		return maybe, gapAnswer
	case answer.Verdict == bridge.VerdictConflict:
		return yes, ""
	case answer.Verdict == bridge.VerdictClean, answer.Verdict == bridge.VerdictChangeConflictsBase:
		return no, ""
	}
	return maybe, gapAnswerError
}

// lowerWaits (R3, R6, R4): "A ready pull request whose merge would add a conflict to a ready pull
// request of higher delivery rank waits", and "A check run that holds a pull request names the pull
// request that holds it" (R6). For the verdict of each pull request n outside the merge queue, and
// each ready pull request q outside it that n's change would add a conflict to (protects), where the
// rules make n's verdict wait for q (mustWait) the verdict names q. The model states no such
// property; its conformance replay compares the verdicts instead. An entry already in the queue is
// queuedConflictNeverFree's. Before the repository's first complete read R8 makes every verdict not
// judged, so R3 holds nothing to judge then.
func (s *scene) lowerWaits() {
	const rule, predicate = "R3", "lowerWaits"
	if s.pastReadGap(rule, predicate) || s.in.Snapshot.ReadAt == nil {
		return
	}
	for _, h := range s.heads {
		members := numbersOf(h)
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			if !held || queuedAndRead(p.PullRequest) {
				continue
			}
			mates := s.matesAt(h.Head, v.Number)
			for _, q := range s.numbers {
				other := s.pulls[q]
				// A pull request that is not ready is protected by nothing (protects).
				if q == v.Number || other.Head == h.Head || queuedAndRead(other.PullRequest) || namesHolder(v, q) || s.readyOf(q).ready == no {
					continue
				}
				switch got, gap := s.protects(h.Head, v.Number, q, mates); got {
				case no:
					continue
				case maybe:
					s.unjudged(rule, predicate, gap)
					continue
				}
				n := v.Number
				line := fmt.Sprintf("#%d at %s is %s, though its change conflicts with ready #%d at %s, which ranks above it by effective delivery rank, and it does not name #%d as its holder",
					n, short(h.Head), bridge.Name(v.Kind), q, short(other.Head), q)
				s.judgeRanked(s.site(rule, predicate, h.Head, n, q, line), func(r ranker) (tri, string) {
					wait, gap := s.mustWait(r, members, n, q)
					return wait.not(), gap
				})
			}
		}
	}
}

// namesHolder is whether verdict v names pull request q as a holder.
func namesHolder(v bridge.PullRequestVerdict, q int) bool {
	return slices.ContainsFunc(v.Holders, func(h bridge.Holder) bool { return h.Number == q })
}

// protects is whether pull request q is one that the change of n at head would add a conflict to, as
// R3 reads it: q is ready and lands alone on the default branch; no pull request of mates, those at
// head and n (matesAt), is a layer of one stack with q by facts read now (stackMates, open where only
// branches relate them); n lands alone, so its change has nothing below it; and the directional
// answer for head against q's head is a conflict. A layer of a stack, q's or n's, is open (gapStack).
func (s *scene) protects(head string, n, q int, mates []int) (tri, string) {
	c := allOf()
	ready := s.readyOf(q)
	c.and(ready.ready, ready.why)
	c.and(s.landsOnDefault(q))
	for _, x := range []int{q, n} {
		if alone, gap := s.aloneOf(x); alone != yes {
			c.and(maybe, gap)
		}
	}
	for _, m := range mates {
		mate, gap := s.stackMates(m, q)
		c.and(mate.not(), gap)
	}
	c.and(s.conflicts(head, s.pulls[q].Head))
	return c.result()
}

// matesAt is the pull requests at head and n, where n is none of them: the pull requests whose
// stack a pull request that n's change at head conflicts with must lie outside (protects,
// conflictingEntry, stackNeverHoldsItself). Its caller only reads it.
func (s *scene) matesAt(head string, n int) []int {
	mates := s.atHead[head]
	if slices.Contains(mates, n) {
		return mates
	}
	return append(slices.Clone(mates), n)
}

// mustWait is whether, under r, the rules make the verdict of n, at the head of members, wait for q
// (R3 read through R6): where n's verdict is its own (it keeps it, or none at its head is ready), q
// ranks strictly above n; else q ranks strictly above every top ready pull request at the head, since
// "with tied top requests ... it is held only when every top request is held" (the model's
// evaluateHeadFrom), and no top is in the merge queue, whose stay keeps the head's one check a success
// (R4; the model's judgedFor .. inQueue). Where the facts leave open which applies, both must agree.
func (s *scene) mustWait(r ranker, members []int, n, q int) (tri, string) {
	own := func() (tri, string) { return s.rankedAbove(r, q, n) }
	keeps, keepsGap := s.keepsOwn(n)
	if keeps == yes {
		return own()
	}
	none, noneGap := s.noneReady(members)
	if none == yes {
		return own()
	}
	atTops := func() (tri, string) {
		exempt, exemptGap := s.queuedTop(r, members)
		if exempt == yes {
			return no, ""
		}
		tops, gap := s.tops(r, members)
		switch {
		case gap != "":
			return maybe, gap
		case len(tops) == 0:
			return own()
		}
		all := allOf()
		for _, m := range tops {
			all.and(s.rankedAbove(r, q, m))
		}
		all.and(exempt.not(), exemptGap)
		return all.result()
	}
	if keeps == no && none == no {
		return atTops()
	}
	a, aGap := own()
	b, bGap := atTops()
	if a == b && a != maybe {
		return a, ""
	}
	return maybe, cmp.Or(keepsGap, noneGap, aGap, bGap)
}

// stackNeverHoldsItself (R7, R6; the model's stackNeverHoldsItself): no holder is the held pull
// request or at its head, and none is a layer of one stack, by facts read now (stackMates), with a
// pull request at that head; and where the held verdict is the pull request's own, its holder is
// outside its stack (sameStack). R7: "The layers of one stack do not hold each other for conflict.
// Another pull request at the same head does not import a conflict holder from that stack into its
// shared verdict." R6: a head is judged once.
func (s *scene) stackNeverHoldsItself() {
	const rule, predicate = "R7", "stackNeverHoldsItself"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			for _, holder := range v.Holders {
				q, held := s.pulls[holder.Number]
				_, heldN := s.pulls[v.Number]
				switch {
				case holder.Number == v.Number || held && q.Head == h.Head:
					s.broke(s.site(rule, predicate, h.Head, v.Number, holder.Number,
						fmt.Sprintf("#%d at %s is held by #%d, at that same head", v.Number, short(h.Head), holder.Number)))
					continue
				case !held || !heldN:
					s.unjudged(rule, predicate, gapNotInSnapshot)
					continue
				}
				result, gap, mate := no, "", 0
				for _, m := range s.matesAt(h.Head, v.Number) {
					switch got, g := s.stackMates(m, holder.Number); got {
					case yes:
						if result != yes {
							result, mate = yes, m
						}
					case maybe:
						if result == no {
							result, gap = maybe, g
						}
					}
				}
				if result != yes {
					// The verdict is the pull request's own where it keeps it or none at its head
					// is ready (R6), so its own stack must not hold it.
					keeps, _ := s.keepsOwn(v.Number)
					none, _ := s.noneReady(numbersOf(h))
					if same, _ := s.sameStack(v.Number, holder.Number); same == yes && (keeps == yes || none == yes) {
						result, mate = yes, v.Number
					}
				}
				switch result {
				case no:
					s.check(rule, predicate)
				case maybe:
					s.unjudged(rule, predicate, gap)
				default:
					s.broke(s.site(rule, predicate, h.Head, v.Number, holder.Number,
						fmt.Sprintf("#%d at %s is held by #%d, a layer of one stack with #%d at that head", v.Number, short(h.Head), holder.Number, mate)))
				}
			}
		}
	}
}

// highestNeverHeld (R6, R25; the model's highestNeverHeld): "The conflict rule does not hold the top
// ready pull request": a pull request ready and landing on the default branch that no such pull
// request outranks by effective rank has a verdict, and no holder but entries already in the merge
// queue holds it. A top ready pull request whose head the evaluation gives no check run breaks it too.
func (s *scene) highestNeverHeld() {
	const rule, predicate = "R6", "highestNeverHeld"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			by, found := 0, false
			for _, holder := range v.Holders {
				if q, held := s.pulls[holder.Number]; !held || !queuedAndRead(q.PullRequest) {
					by, found = holder.Number, true
					break
				}
			}
			if !found {
				s.check(rule, predicate)
				continue
			}
			n := v.Number
			line := fmt.Sprintf("#%d at %s is a top ready pull request, and #%d, no entry of the merge queue, holds it", n, short(h.Head), by)
			s.judgeRanked(s.site(rule, predicate, h.Head, n, by, line), func(r ranker) (tri, string) {
				top, gap := s.isTop(r, n)
				return top.not(), gap
			})
		}
	}
	for _, n := range s.numbers {
		if s.hasVerdict[n] {
			continue
		}
		head := s.pulls[n].Head
		line := fmt.Sprintf("#%d at %s is a top ready pull request, and the evaluation gives its head no check run", n, short(head))
		s.judgeRanked(s.site(rule, predicate, head, n, 0, line), func(r ranker) (tri, string) {
			top, gap := s.isTop(r, n)
			return top.not(), gap
		})
	}
}

// isTop is whether pull request n is a top ready pull request under r (the model's isTop): ready,
// landing on the default branch, and no other pull request ready and landing there ranks strictly
// above it by effective rank.
func (s *scene) isTop(r ranker, n int) (tri, string) {
	if ready := s.readyOf(n); ready.ready != yes {
		if ready.ready == no {
			return no, ""
		}
		return maybe, ready.why
	}
	if lands, gap := s.landsOnDefault(n); lands != yes {
		return lands, gap
	}
	top, gap := yes, ""
	for _, q := range s.numbers {
		if q == n {
			continue
		}
		ready := s.readyOf(q)
		holds, holdsGap := ready.ready, ready.why
		if holds != no {
			lands, landsGap := s.landsOnDefault(q)
			if holds == yes {
				holdsGap = landsGap
			}
			holds = holds.and(lands)
		}
		if holds == no {
			continue
		}
		above, aboveGap := s.rankedAbove(r, q, n)
		switch holds.and(above) {
		case yes:
			return no, ""
		case maybe:
			if top == yes {
				top, gap = maybe, aboveGap
				if holds == maybe {
					gap = holdsGap
				}
			}
		}
	}
	return top, gap
}

// sharedHeadJudgedOnce (R6; the model's evaluateHeadFrom and judgedFor): "GitHub keeps one verdict for
// a commit, so a head that several pull requests share is judged once, at the rank of the
// highest-ranked ready pull request at that head." Where a pull request at a shared head is ready,
// every pull request there that is not queued and keeps no verdict of its own shows that one
// judgement: one class of verdict (verdictScore: held, not judged, or neither) and one set of holders.
func (s *scene) sharedHeadJudgedOnce() {
	const rule, predicate = "R6", "sharedHeadJudgedOnce"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		if len(h.PullRequests) < 2 {
			continue
		}
		switch none, gap := s.noneReady(numbersOf(h)); none {
		case yes:
			continue
		case maybe:
			s.unjudged(rule, predicate, gap)
			continue
		}
		var group []bridge.PullRequestVerdict
		for _, v := range h.PullRequests {
			switch keeps, gap := s.keepsOwn(v.Number); keeps {
			case maybe:
				s.unjudged(rule, predicate, gap)
			case no:
				group = append(group, v)
			}
		}
		if len(group) < 2 {
			continue
		}
		first, apart := group[0], -1
		for k, v := range group[1:] {
			if verdictScore(v) != verdictScore(first) || !slices.Equal(holderNumbers(first), holderNumbers(v)) {
				apart = k + 1
				break
			}
		}
		if apart < 0 {
			s.check(rule, predicate)
			continue
		}
		v := group[apart]
		s.broke(s.site(rule, predicate, h.Head, v.Number, first.Number,
			fmt.Sprintf("#%d and #%d share head %s, where a pull request is ready, yet show two judgements: #%d is %s, held by %v, and #%d is %s, held by %v",
				first.Number, v.Number, short(h.Head), first.Number, bridge.Name(first.Kind), holderNumbers(first), v.Number, bridge.Name(v.Kind), holderNumbers(v))))
	}
}

// verdictScore is the class of a verdict a shared head gives every member (the model's verdictScore): 2
// for held, 1 for not judged, 0 for any verdict that holds nothing.
func verdictScore(v bridge.PullRequestVerdict) int {
	switch v.Kind {
	case bridge.Held:
		return 2
	case bridge.NotJudged:
		return 1
	}
	return 0
}

// holderNumbers is the numbers of v's holders, each once, in order.
func holderNumbers(v bridge.PullRequestVerdict) []int {
	numbers := make([]int, 0, len(v.Holders))
	for _, h := range v.Holders {
		numbers = append(numbers, h.Number)
	}
	slices.Sort(numbers)
	return slices.Compact(numbers)
}

// queuedConflictNeverFree (R25, R4, R7; the model's queuedConflictNeverFree): "A pull request whose
// head conflicts with an entry already in the merge queue waits, whatever that entry's rank, until
// that entry leaves the queue. The window names that entry as the holder." A pull request at a head
// whose directional answer against such an entry's head is a conflict, outside the entry's stack, is
// neither freed nor held without naming that entry. The model exempts a member whose judged-for top
// is queued, whose head's one check stays a success for that stay (R4): a member that keeps its own
// verdict is judged for itself, so it is never exempt.
func (s *scene) queuedConflictNeverFree() {
	const rule, predicate = "R25", "queuedConflictNeverFree"
	if s.pastReadGap(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		members := numbersOf(h)
		queuedHere := slices.ContainsFunc(members, func(m int) bool {
			p, held := s.pulls[m]
			return held && queuedAndRead(p.PullRequest)
		})
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			if !held || queuedAndRead(p.PullRequest) {
				continue
			}
			mates := s.matesAt(h.Head, v.Number)
			for _, e := range s.numbers {
				entry := s.pulls[e]
				if e == v.Number || entry.Head == h.Head || !entry.Queued && !queuePlaceUnread(entry.PullRequest) {
					continue
				}
				if !freedPast(v, e) {
					s.check(rule, predicate)
					continue
				}
				switch got, gap := s.conflictingEntry(h.Head, v.Number, e, mates); got {
				case no:
					s.check(rule, predicate)
					continue
				case maybe:
					s.unjudged(rule, predicate, gap)
					continue
				}
				b := s.site(rule, predicate, h.Head, v.Number, e,
					fmt.Sprintf("#%d at %s is %s, though its change conflicts with #%d, already in the merge queue at %s, and it does not name #%d as its holder",
						v.Number, short(h.Head), bridge.Name(v.Kind), e, short(entry.Head), e))
				if !queuedHere {
					s.broke(b)
					continue
				}
				switch keeps, gap := s.keepsOwn(v.Number); keeps {
				case yes:
					s.broke(b)
				case maybe:
					s.unjudged(rule, predicate, gap)
				default:
					s.judgeRanked(b, func(r ranker) (tri, string) {
						return s.queuedTop(r, members)
					})
				}
			}
		}
	}
}

// freedPast is whether verdict v lets its pull request past entry e: a success, or a wait that only
// a pull request every other rule frees gets, or a hold that does not name e.
func freedPast(v bridge.PullRequestVerdict, e int) bool {
	switch v.Kind {
	case bridge.Free, bridge.ConflictsWithBase, bridge.WaitsForCap, bridge.WaitsForLayer:
		return true
	case bridge.Held:
		return !namesHolder(v, e)
	}
	return false
}

// conflictingEntry is whether pull request e is an entry already in the merge queue that the change
// of n at head conflicts with, outside every stack of a pull request at head (the model's
// queuedConflictIn): e is queued by a read of its queue place at its head and lands on the default
// branch; no pull request of mates, those at head and n (matesAt), is a layer of one stack with e by
// facts read now (stackMates, open where only branches relate them); n lands alone, so its change
// has nothing below it; and the directional answer for head against e's head is a conflict.
func (s *scene) conflictingEntry(head string, n, e int, mates []int) (tri, string) {
	c := allOf()
	entry := s.pulls[e]
	if queuedAndRead(entry.PullRequest) {
		c.and(yes, "")
	} else {
		c.and(maybe, gapQueuePlace)
	}
	c.and(s.landsOnDefault(e))
	if alone, gap := s.aloneOf(n); alone != yes {
		c.and(maybe, gap)
	}
	for _, m := range mates {
		mate, gap := s.stackMates(m, e)
		c.and(mate.not(), gap)
	}
	c.and(s.conflicts(head, entry.Head))
	return c.result()
}

// queuedTop is whether a pull request at the head of members is in the merge queue by a read of its
// queue place and is a top ready pull request there under r (the model's judgedFor, then inQueue):
// no ready pull request at the head ranks strictly above it by effective rank.
func (s *scene) queuedTop(r ranker, members []int) (tri, string) {
	result, gap := no, ""
	for _, m := range members {
		if p, held := s.pulls[m]; !held || !queuedAndRead(p.PullRequest) {
			continue
		}
		outranked, outGap := no, ""
		for _, o := range members {
			if o == m {
				continue
			}
			ready := s.readyOf(o)
			if ready.ready == no {
				continue
			}
			above, aboveGap := s.rankedAbove(r, o, m)
			t := ready.ready.and(above)
			if t == maybe && outGap == "" {
				outGap = aboveGap
				if ready.ready == maybe {
					outGap = ready.why
				}
			}
			outranked = outranked.or(t)
		}
		top := outranked.not()
		if top == maybe && gap == "" {
			gap = outGap
		}
		result = result.or(top)
	}
	if result != maybe {
		gap = ""
	}
	return result, gap
}

// queuedKeepsItsStay (R4; the model's entryRespectsCurrent, as a verdict reads it): "A pull request
// already in the queue lands, also when a conflicting pull request of higher rank becomes ready after
// it entered." Every pull request in the merge queue by a read of its queue place is Queued, during a
// give-way too; one whose queue place was not read at its head is a gap.
func (s *scene) queuedKeepsItsStay() {
	const rule, predicate = "R4", "queuedKeepsItsStay"
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			switch {
			case !held || !p.Queued && !queuePlaceUnread(p.PullRequest):
			case queuePlaceUnread(p.PullRequest):
				s.unjudged(rule, predicate, gapQueuePlace)
			case v.Kind == bridge.Queued:
				s.check(rule, predicate)
			default:
				s.broke(s.site(rule, predicate, h.Head, v.Number, 0,
					fmt.Sprintf("#%d is in the merge queue at its head %s, yet its verdict is %s, not queued", v.Number, short(h.Head), bridge.Name(v.Kind))))
			}
		}
	}
}

// capCount is how the merge queue's places stand before the cap frees a head (R26; the model's capIn
// and the evaluator's admit). low counts each entry of the recorded queue, every entry counting, and
// each pull request outside the queue at the head of an entry, which takes a place since that head's
// one check stays a success (the model's taken). high adds what a move the queue has not read may take:
// each pull request on its way in, and each one freed at the head of one or of a pull request the
// recorded queue names whose queue place was not read. freed is each head the cap freed, with the
// places it takes: one for each pull request freed there, since the head's one check frees them all.
// moving counts the heads that free a pull request where a move the queue has not read leaves open
// whether the window let it in anew.
type capCount struct {
	low, high int
	freed     []capHead
	moving    int
}

// capHead is a head the cap freed and the places it takes.
type capHead struct {
	head   bridge.HeadVerdict
	places int
}

// placesBefore is the moment's capCount. A head where a pull request stays (staysAt) frees nobody new.
func (s *scene) placesBefore() capCount {
	c := capCount{low: len(s.in.Snapshot.Queue)}
	c.high = c.low
	for _, h := range s.heads {
		queuedHere, unreadMove := false, false
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			switch {
			case !held:
			case queuedAndRead(p.PullRequest):
				queuedHere = true
			case queuePlaceUnread(p.PullRequest):
				unreadMove = true
			}
		}
		free := 0
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			if !held || s.named(v.Number) {
				// An entry of the recorded queue is counted among its entries.
				continue
			}
			switch {
			case queuePlaceUnread(p.PullRequest):
				// On its way in: its queue place was not read at its head, and the recorded queue does
				// not name it, as after an entry the queue was not read again.
				c.high++
			case queuedHere:
				c.low++
				c.high++
			case v.Kind == bridge.Free && unreadMove:
				c.high++
			case v.Kind == bridge.Free:
				free++
			}
		}
		switch {
		case queuedHere:
		case unreadMove && slices.ContainsFunc(h.PullRequests, func(v bridge.PullRequestVerdict) bool { return v.Kind == bridge.Free }):
			c.moving++
		case !unreadMove && free > 0:
			c.freed = append(c.freed, capHead{head: h, places: free})
		}
	}
	return c
}

// capRespected (R26, R4; the model's capRespected and capIn): with a cap and the queue read, the heads
// the cap frees take no more places than the cap leaves. R26: "The window lets a ready pull request
// into a repository's merge queue only while the queue holds fewer entries than that repository's cap".
// Counting every place taken before (capCount) and each freed head's places in turn, a head breaks it
// where its places pass the cap, but for the model's exception: "A run that takes more places than the
// cap takes them when it is first and the queue is empty". Where only a move the queue has not read
// makes it pass, it is a gap (gapQueuePlace), and so is each head that frees a pull request where a
// move the queue has not read leaves open whether it enters anew. The bridge publishes no run, so a
// head the evaluation keeps as published escaped the cap with no fact for it: a break.
func (s *scene) capRespected() {
	const rule, predicate = "R26", "capRespected"
	if !s.capActive(rule, predicate) {
		return
	}
	for _, h := range s.heads {
		if h.Kept {
			s.broke(s.site(rule, predicate, h.Head, h.PullRequests[0].Number, 0,
				fmt.Sprintf("the check of %s is kept as published, though the snapshot holds no published run, so the queue cap judged nothing at it", short(h.Head))))
		}
	}
	if read, gap := s.queueRead(); read != yes {
		s.unjudged(rule, predicate, gap)
		return
	}
	c := s.placesBefore()
	limit := int(s.in.QueueCap)
	for range c.moving {
		s.unjudged(rule, predicate, gapQueuePlace)
	}
	low, high := c.low, c.high
	for _, f := range c.freed {
		n := numbersOfKind(f.head, bridge.Free)[0]
		fitsLow := fitsCap(f.places, limit-low, limit)
		fitsHigh := fitsCap(f.places, limit-high, limit)
		switch {
		case fitsHigh:
			s.check(rule, predicate)
		case !fitsLow:
			s.broke(s.site(rule, predicate, f.head.Head, n, 0,
				fmt.Sprintf("#%d at %s is freed into the merge queue for %d places while %d of its cap of %d are taken", n, short(f.head.Head), f.places, low, limit)))
		default:
			s.unjudged(rule, predicate, gapQueuePlace)
		}
		low += f.places
		high += f.places
	}
}

// queueRead is whether the snapshot holds the merge queue as it is at the moment, so R26 can count
// its entries: a read of it is recorded, no older than the repository's last complete read nor than
// readGap, and it names every pull request a read of its queue place found queued.
func (s *scene) queueRead() (tri, string) {
	snap := s.in.Snapshot
	switch {
	case snap.QueueReadAt == nil:
		return maybe, gapQueueNotRead
	case snap.ReadAt != nil && snap.QueueReadAt.Before(*snap.ReadAt):
		return maybe, gapQueueOlder
	case s.in.Now.Sub(*snap.QueueReadAt) > readGap:
		return maybe, gapQueueStale
	}
	for _, n := range s.numbers {
		if p := s.pulls[n]; queuedAndRead(p.PullRequest) && !s.named(n) {
			return maybe, gapQueueMissing
		}
	}
	return yes, ""
}

// named is whether the recorded merge queue names pull request n.
func (s *scene) named(n int) bool {
	return slices.ContainsFunc(s.in.Snapshot.Queue, func(e bridge.QueueEntry) bool { return e.Number == n })
}

// staysAt is whether a pull request at h is in the merge queue, or may be: in it by a read of its queue
// place, on its way in, or named by the recorded queue though its queue place was not read at its
// head. h's one check stays a success for such a stay (R4), and the cap frees nobody new at it.
func (s *scene) staysAt(h bridge.HeadVerdict) bool {
	return slices.ContainsFunc(h.PullRequests, func(v bridge.PullRequestVerdict) bool {
		p, held := s.pulls[v.Number]
		return held && (queuedAndRead(p.PullRequest) || queuePlaceUnread(p.PullRequest))
	})
}

// capByRank (R26, R1, R19; the model's capByRank): with a cap and the queue read, no head waiting for
// the cap goes ahead of a head the cap freed. R26: "it lets in the highest effective delivery rank
// first"; a head with a ready pull request goes ahead of one with none, as the model's capAhead
// reads; and "Pull requests of equal effective rank take places in an order that lets no ready head
// wait for ever; that order is the implementation's", so two heads of equal effective rank are not
// judged against each other.
func (s *scene) capByRank() {
	const rule, predicate = "R26", "capByRank"
	if !s.capActive(rule, predicate) {
		return
	}
	var freed, waiting []bridge.HeadVerdict
	for _, h := range s.heads {
		switch {
		case len(numbersOfKind(h, bridge.WaitsForCap)) > 0:
			waiting = append(waiting, h)
		case !s.staysAt(h) && len(numbersOfKind(h, bridge.Free)) > 0:
			freed = append(freed, h)
		}
	}
	if len(freed) == 0 || len(waiting) == 0 {
		return
	}
	if read, gap := s.queueRead(); read != yes {
		s.unjudged(rule, predicate, gap)
		return
	}
	for _, g := range freed {
		gs := numbersOfKind(g, bridge.Free)
		for _, x := range waiting {
			xs := numbersOfKind(x, bridge.WaitsForCap)
			line := fmt.Sprintf("#%d at %s takes a place in the merge queue while #%d at %s, which goes ahead of it by readiness or effective delivery rank, waits for the cap",
				gs[0], short(g.Head), xs[0], short(x.Head))
			s.judgeRanked(s.site(rule, predicate, g.Head, gs[0], xs[0], line), func(r ranker) (tri, string) {
				ahead, gap := s.capAhead(r, xs, gs)
				return ahead.not(), gap
			})
		}
	}
}

// capWaitsOnlyWhenFull (R26, R3): a pull request waits for the cap only where the cap leaves it no
// place. R26: a ready pull request that every other rule frees "waits outside the queue while the
// queue is at its cap, or while as many ready pull requests that rank above it and that every other
// rule frees also wait as there are free places"; R3: "The queue rule (R25) and the queue cap (R26)
// are the only other reasons the window holds entry". The cap gives places in its order until a head
// finds too few, and it and every head after it wait (the model's capIn): so with places free after
// every head the cap freed, some waiting head that no waiting head goes ahead of needs more places
// than are free, and the queue is not empty of every place, where the first head takes them all.
func (s *scene) capWaitsOnlyWhenFull() {
	const rule, predicate = "R26", "capWaitsOnlyWhenFull"
	if !s.pastGap && (s.in.QueueCap == 0 || capRequirement(s.in.Snapshot) == no) {
		for _, h := range s.heads {
			for _, n := range numbersOfKind(h, bridge.WaitsForCap) {
				s.broke(s.site(rule, predicate, h.Head, n, 0,
					fmt.Sprintf("#%d waits for a queue cap while no cap is enforced on the recorded base", n)))
			}
		}
		return
	}
	if !s.capActive(rule, predicate) {
		return
	}
	var waiting []bridge.HeadVerdict
	for _, h := range s.heads {
		if len(numbersOfKind(h, bridge.WaitsForCap)) > 0 {
			waiting = append(waiting, h)
		}
	}
	if len(waiting) == 0 {
		return
	}
	if read, gap := s.queueRead(); read != yes {
		s.unjudged(rule, predicate, gap)
		return
	}
	c := s.placesBefore()
	limit, freed := int(s.in.QueueCap), 0
	for _, f := range c.freed {
		freed += f.places
	}
	freeLow, freeHigh := limit-c.low-freed, limit-c.high-freed
	site := -1
	for k, w := range waiting {
		if fitsCap(len(numbersOfKind(w, bridge.WaitsForCap)), freeLow, limit) {
			site = k
			break
		}
	}
	if site < 0 {
		// No waiting head fits even the most places that may be free, so the first of them waits.
		s.check(rule, predicate)
		return
	}
	w := waiting[site]
	ws := numbersOfKind(w, bridge.WaitsForCap)
	line := fmt.Sprintf("#%d at %s waits for the cap, though %d of its cap of %d places are free and no waiting head that may go first lacks a place", ws[0], short(w.Head), freeLow, limit)
	s.judgeRanked(s.site(rule, predicate, w.Head, ws[0], 0, line), func(r ranker) (tri, string) {
		high, highGap := s.waitExplained(r, waiting, freeHigh, limit)
		low, lowGap := s.waitExplained(r, waiting, freeLow, limit)
		switch {
		case high == no:
			return no, ""
		case low == yes:
			return yes, ""
		case high == yes && low == no:
			return maybe, gapQueuePlace
		}
		return maybe, cmp.Or(highGap, lowGap)
	})
}

// fitsCap is whether a head of places pull requests finds a place in the queue with free places left
// of limit: enough of them, or every one, where the first head takes them all however many it needs.
func fitsCap(places, free, limit int) bool {
	return places <= free || free == limit
}

// waitExplained is whether, under r, the waits for the cap at waiting are explained with free places
// left: none is free, or a waiting head that no waiting head goes ahead of (capAhead), so that it may
// be the first in the cap's order, finds no place.
func (s *scene) waitExplained(r ranker, waiting []bridge.HeadVerdict, free, limit int) (tri, string) {
	if free <= 0 {
		return yes, ""
	}
	result, gap := no, ""
	for _, w := range waiting {
		ws := numbersOfKind(w, bridge.WaitsForCap)
		if fitsCap(len(ws), free, limit) {
			continue
		}
		first := allOf()
		for _, o := range waiting {
			if o.Head == w.Head {
				continue
			}
			ahead, aheadGap := s.capAhead(r, numbersOfKind(o, bridge.WaitsForCap), ws)
			first.and(ahead.not(), aheadGap)
		}
		got, open := first.result()
		if got == maybe && gap == "" {
			gap = open
		}
		result = result.or(got)
	}
	if result != maybe {
		return result, ""
	}
	return maybe, gap
}

// capAhead is whether the head of the pull requests xs goes ahead of the head of the pull requests gs
// in the cap's order under r (the model's capAhead, but for its order among equals, which is the
// implementation's): a head with a ready pull request before one with none, and else a head whose
// effective rank is strictly above. A head counts at the effective ranks of its ready pull requests,
// or of all of them where none is ready.
func (s *scene) capAhead(r ranker, xs, gs []int) (tri, string) {
	rx, xReady, xGap := s.headReady(xs)
	rg, gReady, gGap := s.headReady(gs)
	byReadiness := rx.and(rg.not())
	same := rx.and(rg).or(rx.not().and(rg.not()))
	above, aboveGap := maybe, cmp.Or(xGap, gGap)
	if rx != maybe && rg != maybe {
		above, aboveGap = s.setAbove(r, rankedBy(xs, xReady, rx), rankedBy(gs, gReady, rg))
	}
	if ahead := byReadiness.or(same.and(above)); ahead != maybe {
		return ahead, ""
	}
	return maybe, cmp.Or(xGap, gGap, aboveGap)
}

// headReady is whether a pull request of ns is ready, those that are, and the gap of the first whose
// readiness is open.
func (s *scene) headReady(ns []int) (tri, []int, string) {
	none, gap := s.noneReady(ns)
	var ready []int
	for _, n := range ns {
		if s.readyOf(n).ready == yes {
			ready = append(ready, n)
		}
	}
	return none.not(), ready, gap
}

// rankedBy is the pull requests a head's effective rank is read from: its ready ones where one is
// ready, else all of them.
func rankedBy(all, ready []int, anyReady tri) []int {
	if anyReady == yes {
		return ready
	}
	return all
}

// noSuccessOnUnread (R8): "When Dispatch cannot read a rank, an issue link or a pull request's state,
// it posts no new success for that pull request, and the status names what it could not read." A
// pull request outside the merge queue whose issue link, issue or state was not read is neither freed
// nor otherwise passed, and its failing verdict names each fact of it not read by its own noun
// (namesFacts), or, before the repository's first complete read, names the repository's GitHub facts
// as a whole, or, where the window has not established the pull request's trunk (trunkRead), names
// its stack. Its give-way success past the read gap is R8's own; a give-way whose bound the record
// cannot place is a gap.
func (s *scene) noSuccessOnUnread() {
	const rule, predicate = "R8", "noSuccessOnUnread"
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			if !held || queuedAndRead(p.PullRequest) {
				continue
			}
			facts := s.unreadFacts(p)
			if len(facts) == 0 {
				continue
			}
			fact := facts[0]
			switch v.Kind {
			case bridge.GivesWay:
				switch {
				case !s.in.Record.ReadTimesRecorded:
					s.unjudged(rule, predicate, gapReadTimes)
				case s.in.Snapshot.ReadAt == nil:
					s.unjudged(rule, predicate, gapWatchStart)
				case s.pastGap:
					s.check(rule, predicate)
				default:
					s.broke(s.site(rule, predicate, h.Head, v.Number, 0,
						fmt.Sprintf("#%d at %s gives way, a new success, within 15 minutes of the repository's last complete read, though %s", v.Number, short(h.Head), fact)))
				}
			case bridge.Free, bridge.ConflictsWithBase, bridge.Queued:
				s.broke(s.site(rule, predicate, h.Head, v.Number, 0,
					fmt.Sprintf("#%d at %s gets a new success (%s), though %s", v.Number, short(h.Head), bridge.Name(v.Kind), fact)))
			default:
				if s.namesFacts(v.Unread, v.Number, facts) {
					s.check(rule, predicate)
					continue
				}
				s.broke(s.site(rule, predicate, h.Head, v.Number, 0,
					fmt.Sprintf("#%d at %s is %s, though %s, and its verdict does not name what was not read", v.Number, short(h.Head), bridge.Name(v.Kind), strings.Join(facts, ", and "))))
			}
		}
	}
}

// namesFacts is whether texts name each of facts of pull request n: for each, a text that names #n and
// carries the fact's noun (factNouns). Before the repository's first complete read, a text that names
// its GitHub facts as a whole names every fact the window could not read. Where the window has not
// established n's trunk (trunkRead), a text that names #n's stack names them too: the window cannot
// tell which change n would land ("For a stack, the window judges every change the request would
// land", R7), so the rank and state its verdict rests on are those of layers it does not know, and
// "a stack (`the stack of #<n>`)" is a fact not read by the spec's own list. A pull request whose
// trunk is established is held to each fact by its own noun, whatever its head.
func (s *scene) namesFacts(texts []string, n int, facts []string) bool {
	if s.in.Snapshot.ReadAt == nil {
		return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, "GitHub") })
	}
	if !s.trunkRead(n) && slices.ContainsFunc(texts, func(text string) bool {
		return namesPull([]string{text}, n) && strings.Contains(text, "stack")
	}) {
		return true
	}
	for _, fact := range facts {
		named := slices.ContainsFunc(texts, func(text string) bool {
			return namesPull([]string{text}, n) && slices.ContainsFunc(factNouns(fact), func(noun string) bool { return strings.Contains(text, noun) })
		})
		if !named {
			return false
		}
	}
	return true
}

// factNouns is the words a status that names an unread fact carries: the issue or the rank for an issue
// link or an issue not read, the state for a state not read.
func factNouns(fact string) []string {
	if fact == gapState {
		return []string{"state"}
	}
	return []string{"issue", "rank"}
}

// giveWayOnlyPastReadGap (R8; the model's giveWayOnlyPastReadGap): a pull request gives way exactly
// while the repository's last complete read is more than 15 minutes old and the pull request is not
// in the merge queue by a read of its queue place. R8: "When the window has read nothing of a
// repository's queue and approvals for 15 minutes, it does not fail the heads of that repository ...
// During that time none of the window's holds applies, the cap of R26 included." Within the bound no
// head gives way. Where the record holds no complete-read times (RecordFacts.ReadTimesRecorded), or
// the repository has no complete read and the record holds no moment the window began to watch it,
// the bound cannot be placed: a gap, never a pass.
func (s *scene) giveWayOnlyPastReadGap() {
	const rule, predicate = "R8", "giveWayOnlyPastReadGap"
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			switch {
			case !held:
				s.unjudged(rule, predicate, gapNotInSnapshot)
				continue
			case !s.in.Record.ReadTimesRecorded:
				s.unjudged(rule, predicate, gapReadTimes)
				continue
			case s.in.Snapshot.ReadAt == nil:
				s.unjudged(rule, predicate, gapWatchStart)
				continue
			}
			queued := queuedAndRead(p.PullRequest)
			want := s.pastGap && !queued
			if (v.Kind == bridge.GivesWay) == want {
				s.check(rule, predicate)
				continue
			}
			age := s.in.Now.Sub(*s.in.Snapshot.ReadAt)
			var line string
			switch {
			case want:
				line = fmt.Sprintf("#%d at %s is %s, though the repository's last complete read began %s before, more than 15 minutes, so it gives way", v.Number, short(h.Head), bridge.Name(v.Kind), age)
			case queued:
				line = fmt.Sprintf("#%d at %s gives way, though it is in the merge queue", v.Number, short(h.Head))
			default:
				line = fmt.Sprintf("#%d at %s gives way, though the repository's last complete read began %s before, within 15 minutes", v.Number, short(h.Head), age)
			}
			s.broke(s.site(rule, predicate, h.Head, v.Number, 0, line))
		}
	}
}
