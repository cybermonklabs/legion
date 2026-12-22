// Package taskwork classifies work in a plan without consulting its runtime state.
package taskwork

// Graph answers whether a task implements or needs work. Leaves do not need an index.
// Reuse the graph to classify several tasks from the same snapshot of a plan.
type Graph[T any] struct {
	tasks []T
	key   func(*T) string
	facts func(*T) (needs []string, implements bool)
	index map[string]int
	seen  map[string]mark
}

type mark uint8

const (
	visiting mark = iota + 1
	withoutWork
	withWork
)

func New[T any](tasks []T, key func(*T) string, facts func(*T) ([]string, bool)) Graph[T] {
	return Graph[T]{tasks: tasks, key: key, facts: facts}
}

func (g *Graph[T]) HasWork(task *T) bool {
	needs, implements := g.facts(task)
	return implements || g.needsWork(needs)
}

func (g *Graph[T]) needsWork(needs []string) bool {
	if len(needs) == 0 {
		return false
	}
	if g.index == nil {
		g.index = make(map[string]int, len(g.tasks))
		for i := range g.tasks {
			g.index[g.key(&g.tasks[i])] = i
		}
		g.seen = make(map[string]mark)
	}
	for _, id := range needs {
		switch g.seen[id] {
		case withoutWork:
			continue
		case visiting, withWork:
			return true
		}
		i, ok := g.index[id]
		if !ok {
			return true
		}
		// Invalid cycles and incomplete records must not suppress branch or merge work.
		g.seen[id] = visiting
		if g.HasWork(&g.tasks[i]) {
			g.seen[id] = withWork
			return true
		}
		g.seen[id] = withoutWork
	}
	return false
}

// ReviewNeedsPullRequest reports whether a task needs a pull request to review its work.
// A real pull request or review assignment takes precedence over this plan fact.
func ReviewNeedsPullRequest(hasWork, skipsMerge bool) bool {
	return hasWork && !skipsMerge
}
