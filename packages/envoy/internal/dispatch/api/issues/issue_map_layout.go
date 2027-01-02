package issues

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchops/issuemap"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	issueMapCardBound = 200
	IssueMapWalkBound = 10000
)

// issueMapPlanNeedsKind is the kind of a link, and of the arrow it lifts to, from a stored
// qualified need of the waiter's selected plan; a blocked_by link and its arrow state no kind.
const issueMapPlanNeedsKind = "plan_needs"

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
	Kind           string
}

type issueMapOutsideIssue struct {
	Key, Title, Status string
}

type issueMapPlace struct {
	depth       int
	child, card string
}

func layoutIssueMap(root string, nodes []issueMapNode, links []issueMapLink, outside map[string]issueMapOutsideIssue) issuemap.IssueMapResponse {
	answer := issuemap.IssueMapResponse{Lanes: []issuemap.IssueMapLane{}, Arrows: []issuemap.IssueMapArrow{}, Outside: []issuemap.IssueMapOutside{}}
	places, reached := placeIssueMapNodes(root, nodes)
	drawn := 0
	for _, i := range reached {
		if places[nodes[i].Key].depth <= 2 {
			drawn++
		}
	}
	if drawn > issueMapCardBound {
		answer.TooMany = &issuemap.IssueMapTooMany{Cards: drawn}
		return answer
	}

	cards := make(map[string]*issuemap.IssueMapCard, drawn)
	ranks := make(map[string]string, drawn)
	laneCards := map[string][]*issuemap.IssueMapCard{}
	laneOf := make(map[string]string, drawn)
	var children []string
	for _, i := range reached {
		node := nodes[i]
		place := places[node.Key]
		if place.depth <= 2 {
			card := &issuemap.IssueMapCard{IssueMapHead: issuemap.IssueMapHead{Key: node.Key, Title: node.Title, Status: node.Status,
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
	laneArrows := map[string][]issuemap.IssueMapArrow{}
	for _, arrow := range answer.Arrows {
		from, fromInLane := laneOf[arrow.From]
		if to, toInLane := laneOf[arrow.To]; fromInLane && toInLane && from == to {
			laneArrows[from] = append(laneArrows[from], arrow)
		}
	}
	for key, lane := range laneCards {
		placeIssueMapColumns(lane, laneArrows[key])
		slices.SortFunc(lane, func(a, b *issuemap.IssueMapCard) int {
			return cmp.Or(cmp.Compare(a.Column, b.Column),
				compareIssueMapPriorities(a.ResolvedPriority, b.ResolvedPriority),
				cmp.Compare(ranks[a.Key], ranks[b.Key]),
				cmp.Compare(a.Key, b.Key))
		})
	}

	if first := laneCards[""]; len(first) > 0 {
		answer.Lanes = append(answer.Lanes, issuemap.IssueMapLane{Cards: derefIssueMapCards(first)})
	}
	slices.SortFunc(heads, func(a, b string) int { return cmp.Or(cmp.Compare(ranks[a], ranks[b]), cmp.Compare(a, b)) })
	for _, head := range heads {
		answer.Lanes = append(answer.Lanes, issuemap.IssueMapLane{Head: &cards[head].IssueMapHead, Cards: derefIssueMapCards(laneCards[head])})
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

func countIssueMapNode(card *issuemap.IssueMapCard, node issueMapNode) {
	card.SubtreeTotal++
	if node.Status == "done" {
		card.SubtreeDone++
	}
	if node.UpdatedAt.After(card.ActiveAt) {
		card.ActiveAt = node.UpdatedAt
	}
}

// liftIssueMapLinks lifts each link to an arrow between the cards that hold its ends, one arrow
// for each kind of link between two cards, or names its target outside the walk: a blocked_by
// link's waiter in waited_on_by, a plan need's in plan_needed_by.
func liftIssueMapLinks(places map[string]issueMapPlace, links []issueMapLink, outside map[string]issueMapOutsideIssue) ([]issuemap.IssueMapArrow, []issuemap.IssueMapOutside) {
	type arrowEnds struct{ from, to, kind string }
	counts := map[arrowEnds]int{}
	waiters := map[string]map[string]bool{}
	planWaiters := map[string]map[string]bool{}
	for _, link := range links {
		waiter, ok := places[link.Waiter]
		if !ok {
			continue
		}
		if target, ok := places[link.Target]; ok {
			if target.card != waiter.card {
				counts[arrowEnds{from: target.card, to: waiter.card, kind: link.Kind}]++
			}
			continue
		}
		if _, ok := outside[link.Target]; ok {
			by := waiters
			if link.Kind == issueMapPlanNeedsKind {
				by = planWaiters
			}
			if by[link.Target] == nil {
				by[link.Target] = map[string]bool{}
			}
			by[link.Target][waiter.card] = true
		}
	}
	arrows := make([]issuemap.IssueMapArrow, 0, len(counts))
	for ends, count := range counts {
		arrows = append(arrows, issuemap.IssueMapArrow{From: ends.from, To: ends.to, Links: count, Kind: ends.kind})
	}
	slices.SortFunc(arrows, func(a, b issuemap.IssueMapArrow) int {
		return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.Kind, b.Kind))
	})
	targets := maps.Clone(waiters)
	for key := range planWaiters {
		if targets[key] == nil {
			targets[key] = map[string]bool{}
		}
	}
	named := make([]issuemap.IssueMapOutside, 0, len(targets))
	for _, key := range slices.Sorted(maps.Keys(targets)) {
		issue := outside[key]
		entry := issuemap.IssueMapOutside{Key: key, Title: issue.Title, Status: issue.Status,
			WaitedOnBy: slices.Sorted(maps.Keys(waiters[key]))}
		if entry.WaitedOnBy == nil {
			entry.WaitedOnBy = []string{}
		}
		if by := planWaiters[key]; by != nil {
			entry.PlanNeededBy = slices.Sorted(maps.Keys(by))
		}
		named = append(named, entry)
	}
	return arrows, named
}

func placeIssueMapColumns(lane []*issuemap.IssueMapCard, arrows []issuemap.IssueMapArrow) {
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

func derefIssueMapCards(lane []*issuemap.IssueMapCard) []issuemap.IssueMapCard {
	copied := make([]issuemap.IssueMapCard, len(lane))
	for i, card := range lane {
		copied[i] = *card
	}
	return copied
}
