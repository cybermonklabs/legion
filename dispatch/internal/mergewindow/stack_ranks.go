package mergewindow

import (
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/deliveryrank"
)

func (w *window) refreshRanks() {
	w.takes = nil
	if w.s.Bot != nil {
		w.takes = make([]botAnswer, len(w.prs))
		for i := range w.prs {
			w.takes[i] = w.readBotTake(i)
		}
	}
	w.sources = make([]rankSources, len(w.prs))
	w.runSources = make([][]int, len(w.prs))
	for i := range w.prs {
		w.sources[i].judged = []int{i}
	}
	w.lend()
	for i := range w.prs {
		for _, layer := range w.chain[i] {
			if !w.readiness[layer].Ready {
				continue
			}
			for _, source := range w.sources[layer].judged {
				if !slices.Contains(w.runSources[i], source) {
					w.runSources[i] = append(w.runSources[i], source)
				}
			}
		}
	}
	w.peer = make([]bool, len(w.prs))
	for q := range w.prs {
		w.peer[q] = w.mayBeAsked(q)
	}
	w.index = nil
}

// layersByHeadRef indexes prs by head branch: each pull request that keeps a HeadRef, the layer a
// chain steps onto for that branch, by its place in prs. LoadWindowSnapshot keeps a HeadRef only
// for the layer it selected of each head branch (delivery's windowLayers), so no loaded snapshot
// names a branch twice; of a snapshot built otherwise, a branch that two pull requests name is
// left out, so no chain steps onto it and its head is the head of no base. newWindow walks the
// chains on it and BaseHeads reads each base branch's head from it, so the two pair the layers
// one way.
func layersByHeadRef(prs []PullRequest) map[string]int {
	byHeadRef, ambiguous := map[string]int{}, map[string]bool{}
	for i, p := range prs {
		if p.HeadRef == "" {
			continue
		}
		if _, seen := byHeadRef[p.HeadRef]; seen {
			ambiguous[p.HeadRef] = true
		}
		byHeadRef[p.HeadRef] = i
	}
	for ref := range ambiguous {
		delete(byHeadRef, ref)
	}
	return byHeadRef
}

func (w *window) lend() {
	for u := range w.prs {
		if !w.readyOnDefault(u) {
			continue
		}
		run := w.stackRun(u)
		for _, layer := range run[:max(len(run)-1, 0)] {
			w.sources[layer].judged = append(w.sources[layer].judged, u)
		}
	}
	for i, sources := range w.sources {
		w.sources[i].holds = sources.judged
		if slices.ContainsFunc(sources.judged[1:], func(u int) bool { return !w.rankReady(u) }) {
			w.sources[i].holds = slices.DeleteFunc(slices.Clone(sources.judged), func(u int) bool {
				return u != i && !w.rankReady(u)
			})
		}
	}
}

func (w *window) mayLendUnreadRank(i int) bool {
	p := &w.prs[i]
	if p.Draft && !StateUnread(*p) || !w.trunkKnown[i] || w.trunk[i] != w.s.DefaultBranch {
		return false
	}
	if w.strictQueueUnread[i] || QueuePlaceUnread(*p) {
		return true
	}
	if w.unreadLayer[i].Unread == "" {
		return w.rankReady(i) && w.botUnread(i) != ""
	}
	if !w.mayLendRank(i) {
		return false
	}
	return w.s.Bot == nil || !w.flying[i] && !w.botLeavesOut(i)
}

func (w *window) stackLending() []deliveryrank.StackLending {
	var lending []deliveryrank.StackLending
	for lower := range w.prs {
		low := &w.prs[lower]
		if !low.Rank.Known || !low.Rank.HasIssue {
			continue
		}
		for _, u := range w.sources[lower].holds[1:] {
			up := &w.prs[u]
			if u == lower || !up.Rank.Known || !up.Rank.HasIssue || up.Rank.IssueKey == low.Rank.IssueKey {
				continue
			}
			stack, ok := w.nativeStack(u)
			if !ok || stack.Number <= 0 || stack.Trunk == "" {
				continue
			}
			lending = append(lending, deliveryrank.StackLending{
				Issue: low.Rank.IssueKey, PullRequest: deliveryrank.PullRequestRef{Repository: w.s.Repo, Number: low.Number},
				Lender: up.Rank.IssueKey, LenderPullRequest: deliveryrank.PullRequestRef{Repository: w.s.Repo, Number: up.Number},
				Stack: deliveryrank.StackRef{Repository: w.s.Repo, Number: stack.Number, Trunk: stack.Trunk},
			})
		}
	}
	return lending
}

func (w *window) stackRun(u int) []int {
	run := w.chain[u]
	if len(run) <= 1 {
		return run
	}
	stack, ok := w.nativeStack(u)
	if !ok {
		return nil
	}
	for _, x := range run {
		if other, read := w.nativeStack(x); read && other != stack {
			return nil
		}
	}
	return run
}

func stackReadNow(p *PullRequest) bool {
	return p.StackKnown && !slices.Contains(p.Unread, UnreadStack)
}

func (w *window) nativeStack(i int) (StackPlace, bool) {
	p := &w.prs[i]
	if p.Stack == nil || !stackReadNow(p) {
		return StackPlace{}, false
	}
	return *p.Stack, true
}

func trunkOf(p PullRequest, defaultBranch string) (string, bool) {
	if stackReadNow(&p) {
		if p.Stack != nil {
			return p.Stack.Trunk, true
		}
		return p.BaseRef, true
	}
	if defaultBranch != "" && p.BaseRef == defaultBranch {
		return p.BaseRef, true
	}
	return "", false
}

// Trunk is where a pull request lands as the window reads its stack now: Known is whether its
// trunk was read (trunkOf), Branch is that trunk, and Run is its landing run of pull request
// numbers, bottom first and ending at the pull request itself, where its stack shows the run now
// (stackRun), nil where it shows none. A pull request based on its trunk is a run of itself.
type Trunk struct {
	Known  bool
	Branch string
	Run    []int
}

// Trunks is each pull request of s's Trunk, by number, read as the window reads it, so a reader
// outside the window takes a stack as the verdict and the rank do.
func Trunks(s Snapshot) map[int]Trunk {
	w := newWindow(s)
	trunks := make(map[int]Trunk, len(w.prs))
	for i, p := range w.prs {
		t := Trunk{Known: w.trunkKnown[i], Branch: w.trunk[i]}
		for _, layer := range w.stackRun(i) {
			t.Run = append(t.Run, w.prs[layer].Number)
		}
		trunks[p.Number] = t
	}
	return trunks
}

func (w *window) walk(i int, byHeadRef map[string]int) ([]int, map[int]bool) {
	target := w.trunk[i]
	if !w.trunkKnown[i] {
		target = w.s.DefaultBranch
	}
	layers := []int{i}
	reach := map[int]bool{i: true}
	for at := i; w.prs[at].BaseRef != target; {
		below, ok := byHeadRef[w.prs[at].BaseRef]
		if !ok || len(layers) == maxChain || reach[below] {
			return nil, reach
		}
		layers = append(layers, below)
		reach[below] = true
		at = below
	}
	slices.Reverse(layers)
	return layers, reach
}
