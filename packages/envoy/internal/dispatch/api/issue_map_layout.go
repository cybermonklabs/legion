package api

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	issueMapCardBound = 200
	issueMapWalkBound = 10000
)

type issueMapNode struct {
	Key              string
	Parent           string
	Title            string
	Status           string
	Priority         *int
	ResolvedPriority *int
	PriorityFrom     *string
	Rank             string
	Claim            *model.IssueClaim
	UpdatedAt        time.Time
}

type issueMapLink struct {
	Waiter, Target string
}

type issueMapOutsideIssue struct {
	Key, Title, Status string
}

type issueMapResponse struct {
	Lanes   []issueMapLane    `json:"lanes"`
	Arrows  []issueMapArrow   `json:"arrows"`
	Outside []issueMapOutside `json:"outside"`
	TooMany *issueMapTooMany  `json:"too_many,omitempty"`
}

type issueMapLane struct {
	Head  *issueMapHead  `json:"head"`
	Cards []issueMapCard `json:"cards"`
}

type issueMapHead struct {
	Key              string            `json:"key"`
	Title            string            `json:"title"`
	Status           string            `json:"status"`
	Priority         *int              `json:"priority"`
	ResolvedPriority *int              `json:"resolved_priority"`
	PriorityFrom     *string           `json:"priority_from"`
	SubtreeDone      int               `json:"subtree_done"`
	SubtreeTotal     int               `json:"subtree_total"`
	ActiveAt         time.Time         `json:"active_at"`
	Claim            *model.IssueClaim `json:"claim,omitempty"`
}

type issueMapCard struct {
	issueMapHead
	Column int      `json:"column"`
	Group  []string `json:"group,omitempty"`
}

type issueMapArrow struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Links int    `json:"links"`
}

type issueMapOutside struct {
	Key        string   `json:"key"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`
	WaitedOnBy []string `json:"waited_on_by"`
}

type issueMapTooMany struct {
	Cards int `json:"cards"`
}

type issueMapPlace struct {
	depth       int
	child, card string
}

func layoutIssueMap(root string, nodes []issueMapNode, links []issueMapLink, outside map[string]issueMapOutsideIssue) issueMapResponse {
	answer := issueMapResponse{Lanes: []issueMapLane{}, Arrows: []issueMapArrow{}, Outside: []issueMapOutside{}}
	places, reached := placeIssueMapNodes(root, nodes)
	drawn := 0
	for _, i := range reached {
		if places[nodes[i].Key].depth <= 2 {
			drawn++
		}
	}
	if drawn > issueMapCardBound {
		answer.TooMany = &issueMapTooMany{Cards: drawn}
		return answer
	}

	cards := make(map[string]*issueMapCard, drawn)
	ranks := make(map[string]string, drawn)
	laneCards := map[string][]*issueMapCard{}
	laneOf := make(map[string]string, drawn)
	var children []string
	for _, i := range reached {
		node := nodes[i]
		place := places[node.Key]
		if place.depth <= 2 {
			card := &issueMapCard{issueMapHead: issueMapHead{Key: node.Key, Title: node.Title, Status: node.Status,
				Priority: node.Priority, ResolvedPriority: node.ResolvedPriority, PriorityFrom: node.PriorityFrom, Claim: node.Claim}}
			cards[node.Key], ranks[node.Key] = card, node.Rank
			if place.depth == 1 {
				children = append(children, node.Key)
			} else {
				laneCards[place.child] = append(laneCards[place.child], card)
				laneOf[node.Key] = place.child
			}
		}
		countIssueMapNode(cards[place.child], node)
		if place.depth >= 2 {
			countIssueMapNode(cards[place.card], node)
		}
	}
	var heads []string
	for _, child := range children {
		if _, isHead := laneCards[child]; isHead {
			heads = append(heads, child)
		} else {
			laneCards[""] = append(laneCards[""], cards[child])
			laneOf[child] = ""
		}
	}

	answer.Arrows, answer.Outside = liftIssueMapLinks(places, links, outside)
	laneArrows := map[string][]issueMapArrow{}
	for _, arrow := range answer.Arrows {
		from, fromInLane := laneOf[arrow.From]
		if to, toInLane := laneOf[arrow.To]; fromInLane && toInLane && from == to {
			laneArrows[from] = append(laneArrows[from], arrow)
		}
	}
	for key, lane := range laneCards {
		placeIssueMapColumns(lane, laneArrows[key])
		slices.SortFunc(lane, func(a, b *issueMapCard) int {
			return cmp.Or(cmp.Compare(a.Column, b.Column),
				compareIssueMapPriorities(a.ResolvedPriority, b.ResolvedPriority),
				cmp.Compare(ranks[a.Key], ranks[b.Key]),
				cmp.Compare(a.Key, b.Key))
		})
	}

	if first := laneCards[""]; len(first) > 0 {
		answer.Lanes = append(answer.Lanes, issueMapLane{Cards: derefIssueMapCards(first)})
	}
	slices.SortFunc(heads, func(a, b string) int { return cmp.Or(cmp.Compare(ranks[a], ranks[b]), cmp.Compare(a, b)) })
	for _, head := range heads {
		answer.Lanes = append(answer.Lanes, issueMapLane{Head: &cards[head].issueMapHead, Cards: derefIssueMapCards(laneCards[head])})
	}
	return answer
}

func placeIssueMapNodes(root string, nodes []issueMapNode) (map[string]issueMapPlace, []int) {
	below := make(map[string][]int, len(nodes))
	for i, node := range nodes {
		below[node.Parent] = append(below[node.Parent], i)
	}
	places := make(map[string]issueMapPlace, len(nodes))
	var reached []int
	reach := func(i int, place issueMapPlace) {
		key := nodes[i].Key
		if _, placed := places[key]; placed || key == root {
			return
		}
		places[key] = place
		reached = append(reached, i)
	}
	for _, i := range below[root] {
		reach(i, issueMapPlace{depth: 1, child: nodes[i].Key, card: nodes[i].Key})
	}
	for next := 0; next < len(reached); next++ {
		parent := nodes[reached[next]].Key
		above := places[parent]
		for _, i := range below[parent] {
			place := issueMapPlace{depth: above.depth + 1, child: above.child, card: above.card}
			if place.depth == 2 {
				place.card = nodes[i].Key
			}
			reach(i, place)
		}
	}
	return places, reached
}

func countIssueMapNode(card *issueMapCard, node issueMapNode) {
	card.SubtreeTotal++
	if node.Status == "done" {
		card.SubtreeDone++
	}
	if node.UpdatedAt.After(card.ActiveAt) {
		card.ActiveAt = node.UpdatedAt
	}
}

func liftIssueMapLinks(places map[string]issueMapPlace, links []issueMapLink, outside map[string]issueMapOutsideIssue) ([]issueMapArrow, []issueMapOutside) {
	type arrowEnds struct{ from, to string }
	counts := map[arrowEnds]int{}
	waiters := map[string]map[string]bool{}
	for _, link := range links {
		waiter, ok := places[link.Waiter]
		if !ok {
			continue
		}
		if target, ok := places[link.Target]; ok {
			if target.card != waiter.card {
				counts[arrowEnds{from: target.card, to: waiter.card}]++
			}
			continue
		}
		if _, ok := outside[link.Target]; ok {
			if waiters[link.Target] == nil {
				waiters[link.Target] = map[string]bool{}
			}
			waiters[link.Target][waiter.card] = true
		}
	}
	arrows := make([]issueMapArrow, 0, len(counts))
	for ends, count := range counts {
		arrows = append(arrows, issueMapArrow{From: ends.from, To: ends.to, Links: count})
	}
	slices.SortFunc(arrows, func(a, b issueMapArrow) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })
	named := make([]issueMapOutside, 0, len(waiters))
	for _, key := range slices.Sorted(maps.Keys(waiters)) {
		issue := outside[key]
		named = append(named, issueMapOutside{Key: key, Title: issue.Title, Status: issue.Status,
			WaitedOnBy: slices.Sorted(maps.Keys(waiters[key]))})
	}
	return arrows, named
}

func placeIssueMapColumns(lane []*issueMapCard, arrows []issueMapArrow) {
	index := make(map[string]int, len(lane))
	for i, card := range lane {
		index[card.Key] = i
	}
	waitsOn := make([][]int, len(lane))
	for _, arrow := range arrows {
		waitsOn[index[arrow.To]] = append(waitsOn[index[arrow.To]], index[arrow.From])
	}
	components := issueMapComponents(waitsOn)
	componentOf := make([]int, len(lane))
	for c, members := range components {
		for _, card := range members {
			componentOf[card] = c
		}
	}
	columns := make([]int, len(components))
	for c, members := range components {
		for _, card := range members {
			for _, target := range waitsOn[card] {
				if componentOf[target] != c {
					columns[c] = max(columns[c], columns[componentOf[target]]+1)
				}
			}
		}
		for _, card := range members {
			lane[card].Column = columns[c]
			if len(members) < 2 {
				continue
			}
			for _, other := range members {
				if other != card {
					lane[card].Group = append(lane[card].Group, lane[other].Key)
				}
			}
			slices.Sort(lane[card].Group)
		}
	}
}

func issueMapComponents(waitsOn [][]int) [][]int {
	const unvisited = -1
	index := make([]int, len(waitsOn))
	low := make([]int, len(waitsOn))
	onStack := make([]bool, len(waitsOn))
	for i := range index {
		index[i] = unvisited
	}
	var stack []int
	var components [][]int
	next := 0
	var visit func(card int)
	visit = func(card int) {
		index[card], low[card] = next, next
		next++
		stack = append(stack, card)
		onStack[card] = true
		for _, target := range waitsOn[card] {
			switch {
			case index[target] == unvisited:
				visit(target)
				low[card] = min(low[card], low[target])
			case onStack[target]:
				low[card] = min(low[card], index[target])
			}
		}
		if low[card] != index[card] {
			return
		}
		var component []int
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[top] = false
			component = append(component, top)
			if top == card {
				break
			}
		}
		components = append(components, component)
	}
	for card := range waitsOn {
		if index[card] == unvisited {
			visit(card)
		}
	}
	return components
}

func compareIssueMapPriorities(a, b *int) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	default:
		return cmp.Compare(*a, *b)
	}
}

func derefIssueMapCards(lane []*issueMapCard) []issueMapCard {
	copied := make([]issueMapCard, len(lane))
	for i, card := range lane {
		copied[i] = *card
	}
	return copied
}
