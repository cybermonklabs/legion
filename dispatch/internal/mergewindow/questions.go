package mergewindow

import (
	"iter"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/conflicts"
)

type question struct {
	x, q   int
	key    ConflictKey
	byRank bool
	noHead bool
}

func (w *window) pairs(i, x, q int) bool {
	head := w.prs[q].Head
	return q != i && (head == "" || head != w.prs[i].Head && head != w.prs[x].Head) && !w.sameStack(i, q) && !w.joinsStack(i, q)
}

func (w *window) ask(i, x, q int, ranks []int) (byRank, ok bool) {
	if !w.pairs(i, x, q) || !w.peer[q] {
		return false, false
	}
	byRank = !w.inFlight(i) && (w.mayLendRank(q) || w.runningHolder(q) || w.queueUnread(q)) && w.countsAgainstRun(q, ranks)
	return byRank, byRank || w.inFlight(q) || w.memberDraftUnread(q)
}

// mayBeAsked is whether a run may ask about a conflict with pull request q at all: q holds
// (holder), holds by its running checks (runningHolder), may hold on a fact not read
// (holderUnread), or is in a merge group (inFlight). None of the four reads the run or the layer
// that asks, so refreshRanks reads them once for each window, into peer, and ask and
// completionIndex read peer for each run and layer.
func (w *window) mayBeAsked(q int) bool {
	return w.holder(q) || w.runningHolder(q) || w.holderUnread(q) || w.inFlight(q)
}

func (w *window) questions(i int) []question {
	return slices.Collect(w.eachQuestion(i))
}

// eachQuestion yields the conflict questions of pull request i's run in questions' order: for
// each layer of its chain, each pull request the layer asks about (ask). judgeRun reads them once,
// so it ranges over them and builds no list.
func (w *window) eachQuestion(i int) iter.Seq[question] {
	return func(yield func(question) bool) {
		if w.queued(i) || !w.trunkKnown[i] || w.chain[i] == nil {
			return
		}
		below := ""
		for _, x := range w.chain[i] {
			ranks := w.layerRanks(x, w.runSources[i])
			for q := range w.prs {
				byRank, ok := w.ask(i, x, q, ranks)
				if !ok {
					continue
				}
				p := &w.prs[q]
				if p.Head == "" {
					if !yield(question{x: x, q: q, byRank: byRank, noHead: true}) {
						return
					}
					continue
				}
				if !yield(question{
					x: x, q: q, byRank: byRank,
					key: ConflictKey{Base: w.s.BaseSHA, Below: below, Head: w.prs[x].Head, Protected: p.Head},
				}) {
					return
				}
			}
			below = w.prs[x].Head
		}
	}
}

func (w *window) layerRanks(x int, runRanks []int) []int {
	if len(runRanks) == 0 {
		return w.sources[x].judged
	}
	return runRanks
}

func (w *window) countsAgainstRun(q int, ranks []int) bool {
	sources := w.sources[q]
	return slices.ContainsFunc(sources.judged, func(s int) bool {
		return (s == q || w.mayLendRank(s)) && w.mayBeAbove(s, ranks)
	})
}

func (w *window) mayBeAbove(s int, ranks []int) bool {
	return !slices.ContainsFunc(ranks, func(r int) bool { return !couldBeAbove(w.prs[s].Rank, w.prs[r].Rank) })
}

func couldBeAbove(a, b DeliveryRank) bool {
	return !a.Known || a.HasIssue && (!b.Known || compareEffective(a, b) == Above)
}

func (w *window) landsThroughHead(i, q int) bool {
	chain := w.chain[q]
	return slices.ContainsFunc(chain[:max(0, len(chain)-1)], func(layer int) bool { return w.prs[layer].Head == w.prs[i].Head })
}

func (w *window) outranks(q int, places []int) bool {
	return w.ranksAbove(w.sources[q].holds, places, compareEffective)
}

func (w *window) ranksAbove(sources, places []int, compare func(a, b DeliveryRank) Order) bool {
	return slices.ContainsFunc(sources, func(s int) bool {
		return w.prs[s].Rank.Known && !slices.ContainsFunc(places, func(r int) bool {
			return !w.prs[r].Rank.Known || compare(w.prs[s].Rank, w.prs[r].Rank) != Above
		})
	})
}

type subjectQuestions struct {
	number    int
	first     bool
	questions []conflicts.Question
}

func (w *window) subjectSets() []subjectQuestions {
	if w.s.Unread != "" {
		return nil
	}
	index := w.completionIndex()
	staged := w.stagedDecisionSubjects()
	var groups []subjectQuestions
	for _, i := range w.askOrder(staged, index) {
		g := subjectQuestions{number: w.prs[i].Number, first: staged[i] || w.readiness[i].Ready && w.botTakes(i)}
		seen := map[conflicts.Question]bool{}
		for _, q := range index.questions[i] {
			if q.noHead {
				continue
			}
			c := conflicts.Question{Below: q.key.Below, Head: q.key.Head, Protected: q.key.Protected}
			if !seen[c] {
				seen[c] = true
				g.questions = append(g.questions, c)
			}
		}
		if len(g.questions) > 0 {
			groups = append(groups, g)
		}
	}
	return groups
}

func (w *window) askOrder(staged map[int]bool, index completionIndex) []int {
	var order []int
	for i := range w.prs {
		if w.subject(i) || index.questions[i] != nil {
			order = append(order, i)
		}
	}
	first := func(x, y bool) int {
		switch {
		case x == y:
			return 0
		case x:
			return -1
		}
		return 1
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if c := first(staged[a], staged[b]); c != 0 {
			return c
		}
		if c := first(w.readiness[a].Ready, w.readiness[b].Ready); c != 0 {
			return c
		}
		if c := postOrder(w.prs[a].Rank, w.prs[b].Rank); c != 0 {
			return c
		}
		return CompareAdmissionReadiness(Admission{Since: w.readiness[a].Since, Number: w.prs[a].Number}, Admission{Since: w.readiness[b].Since, Number: w.prs[b].Number})
	})
	return order
}

func (w *window) stagedDecisionSubjects() map[int]bool {
	if w.s.Bot == nil || len(w.s.Bot.InFlight) == 0 {
		return nil
	}
	priority := make(map[int]bool, len(w.s.Bot.InFlight))
	seen := map[string]bool{}
	for i := range w.prs {
		if !w.inFlight(i) {
			continue
		}
		priority[i] = true
		head := w.prs[i].Head
		sharing := w.atHead[head]
		if len(sharing) < 2 || seen[head] {
			continue
		}
		seen[head] = true
		members := make([]int, 0, len(sharing))
		for _, j := range sharing {
			if w.subject(j) {
				members = append(members, j)
			}
		}
		for _, k := range w.tops(members) {
			priority[members[k]] = true
		}
	}
	return priority
}
