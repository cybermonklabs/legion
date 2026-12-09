package windowjudge

import (
	"fmt"
	"slices"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
)

// The predicates of the rule judge, one function each, named after the merge window model's
// property (tests/models/merge-window/merge_window.qnt) it states for one moment's facts. The model's
// holdChecked reads a post outside a give-way: during one "none of the window's holds applies, the
// cap of R26 included" (R8), so the predicates of holds and of the cap are not evaluated past the read
// gap, where giveWayOnlyPastReadGap judges every verdict instead.

// holdersReady (R3, R2; the model's holdersReady): every conflict holder a verdict names is ready.
// R3: "A ready pull request whose merge would add a conflict to a ready pull request of higher
// delivery rank waits", so only a ready pull request holds; an entry already in the merge queue is
// ready by its queue place (R2, R25). A holder that is no pull request of the snapshot is no ready
// pull request of the window.
func (s *scene) holdersReady() {
	const rule, predicate = "R3", "holdersReady"
	if s.pastGap {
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
// for conflict." An entry already in the merge queue holds "whatever that entry's rank" (R25).
func (s *scene) holdersHigher() {
	const rule, predicate = "R3", "holdersHigher"
	if s.pastGap {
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
					return s.judgedBelow(r, members, n, by)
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
// Where the facts leave open which applies, both must agree.
func (s *scene) judgedBelow(r ranker, members []int, n, q int) (tri, string) {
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
	return maybe, firstGap(keepsGap, noneGap, aGap, bGap)
}

// holdersConflict (R3, R25; the model's holdersConflict): a holder receives a conflict from the held
// change. The conflict is the directional answer to R3's question for the change of the holder's
// layer, at the held head, against the holder's head (conflicts). A layer of a stack lands on the
// layers below it (R7), which this judge does not walk (gapStack).
func (s *scene) holdersConflict() {
	const rule, predicate = "R3", "holdersConflict"
	if s.pastGap {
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

// stackNeverHoldsItself (R7, R6; the model's stackNeverHoldsItself): no holder is the held pull
// request or at its head, and none is a layer of one stack, by facts read now (stackMates), with a
// pull request at that head; and where the held verdict is the pull request's own, its holder is
// outside its stack (sameStack). R7: "The layers of one stack do not hold each other for conflict.
// Another pull request at the same head does not import a conflict holder from that stack into its
// shared verdict." R6: a head is judged once.
func (s *scene) stackNeverHoldsItself() {
	const rule, predicate = "R7", "stackNeverHoldsItself"
	if s.pastGap {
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
				mates := slices.Clone(s.atHead[h.Head])
				if !slices.Contains(mates, v.Number) {
					mates = append(mates, v.Number)
				}
				result, gap, mate := no, "", 0
				for _, m := range mates {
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
// request outranks by effective rank is held by no holder but entries already in the merge queue.
func (s *scene) highestNeverHeld() {
	const rule, predicate = "R6", "highestNeverHeld"
	if s.pastGap {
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

// sharedHeadJudgedOnce (R6; the model's evaluateHeadIn and judgedFor): "GitHub keeps one verdict for
// a commit, so a head that several pull requests share is judged once, at the rank of the
// highest-ranked ready pull request at that head." Where a pull request at a shared head is ready,
// every pull request there that is not queued and keeps no verdict of its own shows that one
// judgement of its conflicts: all are held by the same holders, or none is held.
func (s *scene) sharedHeadJudgedOnce() {
	const rule, predicate = "R6", "sharedHeadJudgedOnce"
	if s.pastGap {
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
			if (v.Kind == bridge.Held) != (first.Kind == bridge.Held) || !slices.Equal(holderNumbers(first), holderNumbers(v)) {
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
// neither freed nor held without naming that entry. One at the head of a queued top ready pull
// request is exempt: that head's one check stays a success for the queued stay (R4).
func (s *scene) queuedConflictNeverFree() {
	const rule, predicate = "R25", "queuedConflictNeverFree"
	if s.pastGap {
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
			for _, e := range s.numbers {
				entry := s.pulls[e]
				if e == v.Number || entry.Head == h.Head || !entry.Queued && !queuePlaceUnread(entry.PullRequest) {
					continue
				}
				if !freedPast(v, e) {
					s.check(rule, predicate)
					continue
				}
				switch got, gap := s.conflictingEntry(h.Head, v.Number, e); got {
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
				s.judgeRanked(b, func(r ranker) (tri, string) {
					return s.queuedTop(r, members)
				})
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
		return !slices.ContainsFunc(v.Holders, func(h bridge.Holder) bool { return h.Number == e })
	}
	return false
}

// conflictingEntry is whether pull request e is an entry already in the merge queue that the change
// of n at head conflicts with, outside every stack of a pull request at head (the model's
// queuedConflictIn): e is queued by a read of its queue place at its head and lands on the default
// branch; no pull request at head is a layer of one stack with e by facts read now (stackMates, open
// where only branches relate them); n lands alone, so its change has nothing below it; and the
// directional answer for head against e's head is a conflict.
func (s *scene) conflictingEntry(head string, n, e int) (tri, string) {
	result, gap := yes, ""
	add := func(t tri, g string) {
		if t == maybe && gap == "" {
			gap = g
		}
		result = result.and(t)
	}
	entry := s.pulls[e]
	if queuedAndRead(entry.PullRequest) {
		add(yes, "")
	} else {
		add(maybe, gapQueuePlace)
	}
	add(s.landsOnDefault(e))
	if alone, g := s.aloneOf(n); alone != yes {
		add(maybe, g)
	}
	mates := slices.Clone(s.atHead[head])
	if !slices.Contains(mates, n) {
		mates = append(mates, n)
	}
	for _, m := range mates {
		mate, g := s.stackMates(m, e)
		add(mate.not(), g)
	}
	add(s.conflicts(head, entry.Head))
	if result != maybe {
		gap = ""
	}
	return result, gap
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

// capRespected (R26, R4; the model's capRespected): with a cap and the queue read, no head where no
// pull request stays in the queue frees a pull request into it while the queue holds as many entries
// as its cap, counting each pull request on its way in. R26: "The window lets a ready pull request
// into a repository's merge queue only while the queue holds fewer entries than that repository's
// cap"; every entry counts, one put in against the window's verdict too.
func (s *scene) capRespected() {
	const rule, predicate = "R26", "capRespected"
	if s.in.QueueCap == 0 || s.pastGap {
		return
	}
	if read, gap := s.queueRead(); read != yes {
		s.unjudged(rule, predicate, gap)
		return
	}
	entries := len(s.in.Snapshot.Queue)
	for _, n := range s.numbers {
		if s.hasVerdict[n] && s.onItsWayIn(n) {
			entries++
		}
	}
	for _, h := range s.heads {
		if h.Kept || s.staysAt(h) {
			continue
		}
		freed := numbersOfKind(h, bridge.Free)
		if len(freed) == 0 {
			continue
		}
		if entries < int(s.in.QueueCap) {
			s.check(rule, predicate)
			continue
		}
		s.broke(s.site(rule, predicate, h.Head, freed[0], 0,
			fmt.Sprintf("#%d at %s is freed into the merge queue while the queue holds %d entries, counting those on their way in, and its cap is %d",
				freed[0], short(h.Head), entries, s.in.QueueCap)))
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

// onItsWayIn is whether pull request n may be in the merge queue though no read says so: its queue
// place was not read at its head, and the recorded queue does not name it, as after an entry the
// queue was not read again. R26 counts it among the queue's entries.
func (s *scene) onItsWayIn(n int) bool {
	p := s.pulls[n]
	return !queuedAndRead(p.PullRequest) && queuePlaceUnread(p.PullRequest) && !s.named(n)
}

// staysAt is whether a pull request at h is in the merge queue by a read of its queue place, or on its
// way in: h's one check stays a success for that stay (R4), and it lets no new entry in.
func (s *scene) staysAt(h bridge.HeadVerdict) bool {
	return slices.ContainsFunc(h.PullRequests, func(v bridge.PullRequestVerdict) bool {
		p, held := s.pulls[v.Number]
		return held && (queuedAndRead(p.PullRequest) || s.onItsWayIn(v.Number))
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
	if s.in.QueueCap == 0 || s.pastGap {
		return
	}
	var freed, waiting []bridge.HeadVerdict
	for _, h := range s.heads {
		switch {
		case len(numbersOfKind(h, bridge.WaitsForCap)) > 0:
			waiting = append(waiting, h)
		case !h.Kept && !s.staysAt(h) && len(numbersOfKind(h, bridge.Free)) > 0:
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

// capAhead is whether the head of the waiting pull requests xs goes ahead of the head of the freed
// pull requests gs under r (the model's capAhead, but for its order among equals, which is the
// implementation's): a head with a ready pull request before one with none, and else a head whose
// effective rank is strictly above. A head counts at the effective ranks of its ready pull requests,
// or of all of them where none is ready.
func (s *scene) capAhead(r ranker, xs, gs []int) (tri, string) {
	rx, xReady, xGap := s.headReady(xs)
	rg, gReady, gGap := s.headReady(gs)
	byReadiness := rx.and(rg.not())
	same := rx.and(rg).or(rx.not().and(rg.not()))
	above, aboveGap := maybe, firstGap(xGap, gGap)
	if rx != maybe && rg != maybe {
		above, aboveGap = s.setAbove(r, rankedBy(xs, xReady, rx), rankedBy(gs, gReady, rg))
	}
	if ahead := byReadiness.or(same.and(above)); ahead != maybe {
		return ahead, ""
	}
	return maybe, firstGap(xGap, gGap, aboveGap)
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
// nor otherwise passed, and its failing verdict names an unread fact of it, or the repository unread
// as a whole before its first complete read. Its give-way success past the read gap is R8's own; a
// give-way whose bound the record cannot place is a gap.
func (s *scene) noSuccessOnUnread() {
	const rule, predicate = "R8", "noSuccessOnUnread"
	for _, h := range s.heads {
		for _, v := range h.PullRequests {
			p, held := s.pulls[v.Number]
			if !held || queuedAndRead(p.PullRequest) {
				continue
			}
			fact := s.unreadFact(p)
			if fact == "" {
				continue
			}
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
				if namesPull(v.Unread, v.Number) || s.in.Snapshot.ReadAt == nil && len(v.Unread) > 0 {
					s.check(rule, predicate)
					continue
				}
				s.broke(s.site(rule, predicate, h.Head, v.Number, 0,
					fmt.Sprintf("#%d at %s is %s, though %s, and its verdict does not name what was not read", v.Number, short(h.Head), bridge.Name(v.Kind), fact)))
			}
		}
	}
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
