package specgraph

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

type edge struct {
	to, relation string
}

func findLoops(edges map[string][]edge) [][]string {
	for node := range edges {
		slices.SortFunc(edges[node], func(a, b edge) int { return cmp.Or(cmp.Compare(a.to, b.to), cmp.Compare(a.relation, b.relation)) })
	}
	var loops [][]string
	for _, part := range loopParts(edges) {
		loops = append(loops, shortestCycle(edges, slices.Min(part), part))
	}
	slices.SortFunc(loops, func(a, b []string) int { return cmp.Compare(a[0], b[0]) })
	return loops
}

func loopParts(edges map[string][]edge) [][]string {
	index := map[string]int{}
	low := map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	var parts [][]string
	var visit func(node string)
	visit = func(node string) {
		index[node], low[node] = len(index), len(index)
		stack = append(stack, node)
		onStack[node] = true
		for _, e := range edges[node] {
			if _, seen := index[e.to]; !seen {
				visit(e.to)
				low[node] = min(low[node], low[e.to])
			} else if onStack[e.to] {
				low[node] = min(low[node], index[e.to])
			}
		}
		if low[node] == index[node] {
			var part []string
			for {
				member := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[member] = false
				part = append(part, member)
				if member == node {
					break
				}
			}
			if len(part) > 1 || slices.ContainsFunc(edges[node], func(e edge) bool { return e.to == node }) {
				parts = append(parts, part)
			}
		}
	}
	for _, node := range slices.Sorted(maps.Keys(edges)) {
		if _, seen := index[node]; !seen {
			visit(node)
		}
	}
	return parts
}

func statementEdges(statements []Statement) map[string][]edge {
	held := make(map[string]bool, len(statements))
	for _, s := range statements {
		held[s.ID] = true
	}
	edges := map[string][]edge{}
	for _, s := range statements {
		if held[s.Parent] {
			edges[s.ID] = append(edges[s.ID], edge{to: s.Parent, relation: statementParent.member})
		}
		for _, id := range s.Serves {
			if held[id] {
				edges[s.ID] = append(edges[s.ID], edge{to: id, relation: statementServes.member})
			}
		}
	}
	return edges
}

func shortestCycle(edges map[string][]edge, start string, part []string) []string {
	type step struct {
		from, relation string
	}
	previous := map[string]step{}
	queue := []string{start}
	var end step
	found := false
	for len(queue) > 0 && !found {
		node := queue[0]
		queue = queue[1:]
		for _, e := range edges[node] {
			if !slices.Contains(part, e.to) {
				continue
			}
			if e.to == start {
				end, found = step{from: node, relation: e.relation}, true
				break
			}
			if _, seen := previous[e.to]; !seen {
				previous[e.to] = step{from: node, relation: e.relation}
				queue = append(queue, e.to)
			}
		}
	}
	path := []string{start, end.relation}
	for node := end.from; node != start; node = previous[node].from {
		path = append(path, node, previous[node].relation)
	}
	path = append(path, start)
	slices.Reverse(path)
	return path
}

func loopDetail(cycle []string) string {
	var b strings.Builder
	b.WriteString(Cut(cycle[0]))
	for i := 1; i+1 < len(cycle); i += 2 {
		b.WriteString(" -[" + cycle[i] + "]-> " + Cut(cycle[i+1]))
	}
	return b.String()
}
