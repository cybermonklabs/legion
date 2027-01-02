package mergewindow

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/deliveryrank"
)

func (w *window) capOrderByScan(candidates []capCandidate) []capCandidate {
	left := slices.Clone(candidates)
	order := make([]capCandidate, 0, len(left))
	for len(left) > 0 {
		var eligible []capCandidate
		for _, c := range left {
			if !slices.ContainsFunc(left, func(o capCandidate) bool {
				return slices.ContainsFunc(o.subjects, func(i int) bool { return slices.Contains(c.below, i) })
			}) {
				eligible = append(eligible, c)
			}
		}
		if len(eligible) == 0 {
			eligible = left
		}
		ready := slices.ContainsFunc(eligible, func(c capCandidate) bool { return c.ready })
		next := -1
		for k, c := range eligible {
			if c.ready != ready || slices.ContainsFunc(eligible, func(o capCandidate) bool {
				return o.ready == ready && w.ranksAbove(o.sources, c.sources, CompareRank)
			}) {
				continue
			}
			if next < 0 || readyBefore(c, eligible[next]) {
				next = k
			}
		}
		took := eligible[next]
		order = append(order, took)
		left = slices.DeleteFunc(left, func(c capCandidate) bool { return c.head == took.head })
	}
	return order
}

// capOrder keeps the order that a scan of every pair of candidates at each step gives, over random
// candidates: shared heads, subjects below other candidates (cycles among them too), both
// readinesses, ranks of two projects with ties, unread ranks, ranks with no Dispatch issue,
// candidates with no sources, and readiness times with ties and gaps.
//
// Fails where capOrder's counts drift from the candidates left or eligible, where its places in the
// order of ranks (capRanks) disagree with a comparison of every pair of sources, or where its ties
// break another way.
func TestCapOrderKeepsTheOrderOfAScanOfEveryPair(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(7, 19))
	subset := func(n, of int) []int {
		var s []int
		for range r.IntN(n + 1) {
			if i := r.IntN(of); !slices.Contains(s, i) {
				s = append(s, i)
			}
		}
		return s
	}
	order := func(w *window, f func(*window, []capCandidate) []capCandidate, cands []capCandidate) (got []capCandidate, panicked bool) {
		defer func() { panicked = recover() != nil }()
		return f(w, slices.Clone(cands)), false
	}
	compared := 0
	for trial := range 20000 {
		prs := make([]PullRequest, 2+r.IntN(12))
		for i := range prs {
			project, place := []string{"ACME", "BETA"}[r.IntN(2)], r.IntN(6)
			own := deliveryrank.Base{Issue: fmt.Sprintf("%s-%d", project, place), Project: project, Board: fmt.Sprintf("%04d", place)}
			prs[i] = PullRequest{Number: i + 1, Rank: DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue, Project: own.Project,
				Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
			switch r.IntN(8) {
			case 0:
				prs[i].Rank = DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", i+1)}
			case 1:
				prs[i].Rank = DeliveryRank{Known: true}
			}
		}
		w := &window{prs: prs}
		cands := make([]capCandidate, r.IntN(12))
		for k := range cands {
			c := capCandidate{head: r.IntN(len(cands) + 1), ready: r.IntN(2) == 0, number: 1 + r.IntN(len(prs)),
				subjects: subset(2, len(prs)), sources: subset(3, len(prs)), below: subset(2, len(prs))}
			if r.IntN(4) > 0 {
				c.since = time.Unix(int64(r.IntN(4)), 0)
			}
			if len(c.sources) == 0 && r.IntN(8) > 0 {
				c.sources = []int{r.IntN(len(prs))}
			}
			cands[k] = c
		}
		got, gotPanic := order(w, (*window).capOrder, cands)
		want, wantPanic := order(w, (*window).capOrderByScan, cands)
		if gotPanic != wantPanic || !reflect.DeepEqual(got, want) {
			heads := func(cs []capCandidate) []int {
				var h []int
				for _, c := range cs {
					h = append(h, c.head)
				}
				return h
			}
			var lines []string
			for k, c := range cands {
				lines = append(lines, fmt.Sprintf("%d: head %d subjects %v below %v ready %t sources %v since %d/%t number %d",
					k, c.head, c.subjects, c.below, c.ready, c.sources, c.since.Unix(), c.since.IsZero(), c.number))
			}
			var ranks []string
			for _, p := range prs {
				ranks = append(ranks, fmt.Sprintf("%s(known %t, issue %t)", p.Rank.IssueKey, p.Rank.Known, p.Rank.HasIssue))
			}
			t.Fatalf("trial %d: capOrder heads %v (panic %t), a scan of every pair %v (panic %t)\nranks %v\n%s",
				trial, heads(got), gotPanic, heads(want), wantPanic, ranks, strings.Join(lines, "\n"))
		}
		if !wantPanic && len(want) > 1 {
			compared++
		}
	}
	if compared < 10000 {
		t.Fatalf("compared the orders of only %d sets of two candidates or more", compared)
	}
}

// An outcome of the replay that puts a layer in the queue takes a place of the default branch's
// queue only where its stack puts it on the default branch, since the queue read covers that queue
// alone. #2, a layer based on #1's branch b1, has its stack and queue place unread. In the outcome
// that queues #2 in no stack, its trunk is b1 and the window's queue holds no entry for it.
// Control: the outcome that queues #2 in a stack on main holds its entry. Without the check, the
// queue holds #2 in both outcomes, so it takes a place of main's queue for work that lands on b1.
func TestAQueuedOutcomeOffTheDefaultBranchTakesNoQueuePlace(t *testing.T) {
	t.Parallel()
	s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", QueueCap: 1, PullRequests: []PullRequest{
		{Number: 1, Head: "h1", HeadRef: "b1", BaseRef: "main", StackKnown: true, Stack: &StackPlace{Number: 7, Trunk: "main"}},
		{Number: 2, Head: "h2", HeadRef: "b2", BaseRef: "b1", Unread: []string{UnreadStack, UnreadQueue}},
	}}
	w := newWindow(s)
	facts := []replayFact{
		{key: replayKey{kind: replayQueue, name: "the queue of #2"}, pull: 2, members: []int{1}},
		{key: replayKey{kind: replayStack, name: "the stack of #2"}, pull: 2, members: []int{1}},
	}
	for _, row := range []struct {
		name   string
		stack  int
		trunk  string
		queued bool
	}{
		{"in no stack", 0, "b1", false},
		{"control: in a stack on main", 1, "main", true},
	} {
		v, _ := w.world(facts, []int{1, row.stack}, nil, nil, [][]StackPlace{nil, {{Number: 7, Trunk: "main"}}}, nil)
		if !v.prs[1].Queued || v.trunk[1] != row.trunk {
			t.Fatalf("%s: #2 queued %t on trunk %q; want queued on %q", row.name, v.prs[1].Queued, v.trunk[1], row.trunk)
		}
		if got := v.recorded(2); got != row.queued {
			t.Errorf("%s: the queue holds #2 %t (%v); want %t", row.name, got, v.s.Queue, row.queued)
		}
		if w.recorded(2) {
			t.Fatalf("%s: the replay changed the window's own queue to %v", row.name, w.s.Queue)
		}
	}
}
