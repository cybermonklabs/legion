package api

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	// issueMapCardBound is the most cards the map draws: over it, the answer holds too_many.
	issueMapCardBound = 200
	// issueMapWalkBound is the most descendant issues the map read walks.
	issueMapWalkBound = 10000
)

// issueMapNode is one issue of the subtree below the map's root, as the route's walk reads it.
// Parent is the key of the issue above it, the root's own key for a child. Priority,
// ResolvedPriority and PriorityFrom are the issue read's, resolved in SQL; the layout reads
// them only for drawn cards.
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

// issueMapLink is one blocked-by link whose waiter is in the subtree: Waiter waits on Target.
type issueMapLink struct {
	Waiter, Target string
}

// issueMapOutsideIssue is an issue outside the subtree that a link of the subtree waits on.
type issueMapOutsideIssue struct {
	Key, Title, Status string
}

// issueMapResponse is GET /api/v1/issues/{key}/map and GET /api/v2/issues/{key}/map. Lanes,
// Arrows and Outside are always present, as [] when they hold nothing; TooMany is present only
// over issueMapCardBound drawn cards, and the three lists are then empty.
type issueMapResponse struct {
	Lanes   []issueMapLane    `json:"lanes"`
	Arrows  []issueMapArrow   `json:"arrows"`
	Outside []issueMapOutside `json:"outside"`
	TooMany *issueMapTooMany  `json:"too_many,omitempty"`
}

// issueMapLane is a child with children of its own, at Head, and the cards of its children; the
// first lane's Head is null and its cards are the children that have no children.
type issueMapLane struct {
	Head  *issueMapHead  `json:"head"`
	Cards []issueMapCard `json:"cards"`
}

// issueMapHead is a lane's head and the common fields of every drawn card. SubtreeDone,
// SubtreeTotal and ActiveAt are the values the issue read gives a child (model.IssueChild):
// its subtree, itself included, every status.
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

// issueMapCard stands in a dependency column of its lane. Group is absent unless the card
// waits on other cards of its lane in a loop: it then names the loop's other cards, by key.
type issueMapCard struct {
	issueMapHead
	Column int      `json:"column"`
	Group  []string `json:"group,omitempty"`
}

// issueMapArrow runs from a card to a card that waits on it. Links counts the blocked-by links
// below the two cards that give it.
type issueMapArrow struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Links int    `json:"links"`
}

// issueMapOutside is an issue outside the subtree that cards wait on, and those cards' keys.
type issueMapOutside struct {
	Key        string   `json:"key"`
	Title      string   `json:"title"`
	Status     string   `json:"status"`
	WaitedOnBy []string `json:"waited_on_by"`
}

// issueMapTooMany stands in the answer for lanes past issueMapCardBound: the count of drawn cards.
type issueMapTooMany struct {
	Cards int `json:"cards"`
}

// issueMapPlace is where an issue of the subtree stands: its depth below the root, the child at
// or above it, and the drawn card it maps to: itself down to a grandchild, the grandchild above
// it deeper down.
type issueMapPlace struct {
	depth       int
	child, card string
}

// layoutIssueMap lays out the map of root's tree from nodes, the issues below root; links, the
// blocked-by links whose waiter is one of them; and outside, by key, the issues outside the
// subtree that those links wait on. It reads no store: the route's walk reads what it lays out.
// The order of its input decides nothing.
//
// The drawn cards are root's children and grandchildren. A child with children heads a
// lane of its children. The children that have none are the first lane, which has no head and
// is left out when it holds no card. Each card counts its own subtree, as issueChildrenStatement
// counts a child.
//
// Each issue maps to the drawn card at or above it, and a link gives an arrow from its target's
// card to its waiter's card, unless both map to one card. Links that give one arrow add
// to its count, and an arrow each way stays an arrow each way. A link whose target is outside the
// subtree names the waiter's card on that outside issue. A target that is neither in the
// subtree nor in outside gives nothing, since the map has nothing of it to draw.
//
// Over issueMapCardBound drawn cards, the answer holds too_many and three empty lists.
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

	// A lane is keyed by its head, and the first lane by "", which is no issue's key; laneOf is
	// the lane of each card that is no head. The walk reaches each issue after the issues above
	// it, so the cards an issue counts toward stand before it is counted.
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

// placeIssueMapNodes walks nodes down from root, a level at a time, and answers where each issue
// it reaches stands, with the indexes of those issues in nodes in the order it reached them. An
// issue it does not reach from root, and a second node of a key it reached, stand nowhere, so a
// parent chain that loops back to root or to an issue already walked ends there.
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
	// reached grows as the walk goes, so the loop reads its length at each step.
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

// countIssueMapNode counts node in card's subtree as issueChildrenStatement's rollup does: one
// more issue, one more done issue when its status is done, and the newest updated_at.
func countIssueMapNode(card *issueMapCard, node issueMapNode) {
	card.SubtreeTotal++
	if node.Status == "done" {
		card.SubtreeDone++
	}
	if node.UpdatedAt.After(card.ActiveAt) {
		card.ActiveAt = node.UpdatedAt
	}
}

// liftIssueMapLinks lifts each link to the drawn cards at or above its two ends, as
// layoutIssueMap says, and answers the arrows sorted by from then to, and the outside issues
// sorted by key, each with the keys of the cards that wait on it, sorted, each once.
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

// placeIssueMapColumns sets the column and the group of each card of one lane, from
// arrows, each of which joins two of the lane's cards. The cards that wait on each other in a
// loop, a strongly connected component of two or more cards, are a group: each names the others,
// sorted, and the group stands in one column, as one card does. A card or group stands in column
// 0 when it waits on no other card of its lane, else one column after the latest card of its
// lane, outside it, that it waits on.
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
	// issueMapComponents answers a component only after each component it waits on, so the
	// columns of those are set when its own is read.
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

// issueMapComponents answers the strongly connected components of the graph in which card i
// waits on each card of waitsOn[i], by Tarjan's algorithm. It answers each component after every
// component that one of its cards waits on. Its recursion is as deep as the longest chain of
// waits, which is at most the cards of one lane, and a lane holds at most issueMapCardBound.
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

// compareIssueMapPriorities orders two resolved priorities P0 first, with none last.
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

// derefIssueMapCards copies a lane's cards into the answer, in their order.
func derefIssueMapCards(lane []*issueMapCard) []issueMapCard {
	copied := make([]issueMapCard, len(lane))
	for i, card := range lane {
		copied[i] = *card
	}
	return copied
}
