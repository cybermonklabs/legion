package plan

import (
	"fmt"
	"slices"
	"strings"
)

// waitKind is the kind of a node of a plan's waits (waitGraph). The first five are the events of
// the Design's part "Waits in a circle", in the order a reason names a cycle from; the last two
// group waits and are no event of their own, so a reason names none of them.
type waitKind uint8

const (
	waitStart  waitKind = iota // the start of a task
	waitReport                 // the report of one step of a task
	waitLast                   // the pass of a task's last step
	waitFinish                 // the finish of a task: each thing R7 asks of done holds, but its merge
	waitMerge                  // the merge of a task that merges by itself
	// waitAttested is the report of each step that attests the task.
	waitAttested
	// waitBuiltOn is waitAttested of each task the task builds on: its needs, theirs, and so on.
	waitBuiltOn
)

// waitNode is one node of a plan's waits: its kind, the index of its task in the plan, and for a
// report the index of its step in the task (from 0).
type waitNode struct {
	kind       waitKind
	task, step int
}

// waitGraph is the waits of a plan of tasks at the top, each node waiting for each node of its
// deps, as the Design's part "Waits in a circle" lists them:
//
//   - the report of a task's first step waits for the start of the task, and each later step's
//     report for the report of the step before it (this release refuses joins, so each group of
//     steps is one step);
//   - the start of a task waits, for each task that it needs, for the merge of that task where that
//     task merges by itself and this task does not attest it, and otherwise for the pass of its
//     last step (R7);
//   - the pass of a task's last step waits for the report of its last step;
//   - the finish of a task waits for the pass of its last step, the report of each step that
//     attests it, the report of each step that attests a task that it builds on (R24), and for
//     each other task that its steps attest to be done;
//   - the merge of a task waits for its finish and for each task that it needs to be done.
//
// A task is done at its merge where it merges by itself, and otherwise at its finish. A task that
// names no steps runs the project's default steps, which hold the step implementer (Supported
// refuses default steps without it), and whose steps that attest attest that task alone: the
// graph gives it the one step implementer, which keeps every wait between tasks that the default
// steps make. This release refuses parts and sub-owners (Supported), so no task waits for a parent
// or a part here.
//
// The waits of the tasks that a task builds on are grouped (waitBuiltOn), so the graph holds a
// number of waits linear in the plan's tasks, needs and steps, and so does released.
type waitGraph struct {
	nodes []waitNode
	deps  [][]int
	// at is the index of each task's start node; the task's other fixed nodes follow it in the
	// order of waitKind, then one report node for each of its steps.
	at []int
	// steps is how many steps each task's graph holds.
	steps []int
	// merges is whether each task merges by itself (Merging).
	merges []bool
	// needs is each task's needs, by index.
	needs [][]int
	// targets is each task that the steps of each task attest, and attesting says which of its
	// steps attest (attestingStep).
	targets   [][]int
	attesting [][]bool
}

// node is the node of kind of task, for each kind but waitReport (report): the fixed nodes follow
// the start in the order of waitKind, with no report among them.
func (g *waitGraph) node(kind waitKind, task int) int {
	if kind > waitReport {
		return g.at[task] + int(kind) - 1
	}
	return g.at[task]
}

// report is the node of the report of step step of task.
func (g *waitGraph) report(task, step int) int {
	return g.at[task] + int(waitBuiltOn) + step
}

// done is the node at which task is done: its merge where it merges by itself, else its finish.
func (g *waitGraph) done(task int) int {
	if g.merges[task] {
		return g.node(waitMerge, task)
	}
	return g.node(waitFinish, task)
}

// attests says whether a step of task attests other.
func (g *waitGraph) attests(task, other int) bool {
	for _, target := range g.targets[task] {
		if target == other {
			return true
		}
	}
	return false
}

// newWaitGraph is the waits of p, its roles as roles (RolesOf) gives them. Each need of p names a
// task of p (FromBlocks), and the needs form no cycle (Validate reads the waits only then).
func newWaitGraph(p Plan, roles map[string]RoleDef) *waitGraph {
	n := len(p.Tasks)
	g := &waitGraph{at: make([]int, n), steps: make([]int, n), merges: make([]bool, n), needs: make([][]int, n),
		targets: make([][]int, n), attesting: make([][]bool, n)}
	index := make(map[string]int, n)
	for i, task := range p.Tasks {
		index[task.ID] = i
	}
	for _, id := range Merging(p.Tasks) {
		g.merges[index[id]] = true
	}
	implements := make([]bool, n)
	for i, task := range p.Tasks {
		for _, id := range task.Needs {
			if j, ok := index[id]; ok {
				g.needs[i] = append(g.needs[i], j)
			}
		}
		g.steps[i] = max(len(task.Steps), 1)
		g.attesting[i] = make([]bool, g.steps[i])
		implements[i] = len(task.Steps) == 0
		for s, step := range task.Steps {
			def := roles[step.Role]
			implements[i] = implements[i] || def.Type == TypeImplementation
			g.attesting[i][s] = attestingStep(step, def)
		}
	}
	inputs := implementationInputs(g.needs, implements)
	for i := range p.Tasks {
		if !slices.Contains(g.attesting[i], true) {
			continue
		}
		if implements[i] {
			g.targets[i] = []int{i}
		} else {
			g.targets[i] = inputs(i)
		}
	}
	for i := range p.Tasks {
		g.at[i] = len(g.nodes)
		for kind := waitStart; kind <= waitBuiltOn; kind++ {
			if kind != waitReport {
				g.nodes = append(g.nodes, waitNode{kind: kind, task: i})
			}
		}
		for s := range g.steps[i] {
			g.nodes = append(g.nodes, waitNode{kind: waitReport, task: i, step: s})
		}
	}
	attesters := make([][]int, n)
	for i := range p.Tasks {
		for s, attests := range g.attesting[i] {
			if !attests {
				continue
			}
			for _, target := range g.targets[i] {
				attesters[target] = append(attesters[target], g.report(i, s))
			}
		}
	}
	g.deps = make([][]int, len(g.nodes))
	for i := range p.Tasks {
		g.deps[g.report(i, 0)] = []int{g.node(waitStart, i)}
		for s := 1; s < g.steps[i]; s++ {
			g.deps[g.report(i, s)] = []int{g.report(i, s-1)}
		}
		var start []int
		for _, j := range g.needs[i] {
			if g.merges[j] && !g.attests(i, j) {
				start = append(start, g.node(waitMerge, j))
			} else {
				start = append(start, g.node(waitLast, j))
			}
		}
		g.deps[g.node(waitStart, i)] = start
		g.deps[g.node(waitLast, i)] = []int{g.report(i, g.steps[i]-1)}
		finish := []int{g.node(waitLast, i), g.node(waitAttested, i), g.node(waitBuiltOn, i)}
		for _, j := range g.targets[i] {
			if j != i {
				finish = append(finish, g.done(j))
			}
		}
		g.deps[g.node(waitFinish, i)] = finish
		if g.merges[i] {
			merge := []int{g.node(waitFinish, i)}
			for _, j := range g.needs[i] {
				merge = append(merge, g.done(j))
			}
			g.deps[g.node(waitMerge, i)] = merge
		}
		g.deps[g.node(waitAttested, i)] = attesters[i]
		var builtOn []int
		for _, j := range g.needs[i] {
			builtOn = append(builtOn, g.node(waitAttested, j), g.node(waitBuiltOn, j))
		}
		g.deps[g.node(waitBuiltOn, i)] = builtOn
	}
	return g
}

// attestingStep says whether step, of the role def, attests implementation work (R24), by the rule
// of the daemon's record (record.AttestingStep): a step of the type testing or review, but the
// owner's acceptance and a step of the key owner.
func attestingStep(step Step, def RoleDef) bool {
	return step.Role != "acceptance" && !(Agent{Key: step.Key}).Owner() && (def.Type == TypeTesting || def.Type == TypeReview)
}

// implementationInputs answers, for a task, each task that implements whose work it reads: its
// needs, through each need that implements nothing to that need's own needs, in the plan's order
// of first reach, as the workflow core reads the inputs of a task that implements nothing.
func implementationInputs(needs [][]int, implements []bool) func(int) []int {
	return func(task int) []int {
		seen := map[int]bool{}
		var found []int
		stack := append([]int(nil), needs[task]...)
		for i, j := 0, len(stack)-1; i < j; i, j = i+1, j-1 {
			stack[i], stack[j] = stack[j], stack[i]
		}
		for len(stack) > 0 {
			id := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[id] {
				continue
			}
			seen[id] = true
			if implements[id] {
				found = append(found, id)
				continue
			}
			for k := len(needs[id]) - 1; k >= 0; k-- {
				stack = append(stack, needs[id][k])
			}
		}
		return found
	}
}

// released is whether each node's waits end: a node is released once each node it waits for is,
// by Kahn's order, in time linear in the graph.
func (g *waitGraph) released() []bool {
	waiting := make([]int, len(g.nodes))
	waiters := make([][]int, len(g.nodes))
	var ready []int
	for node, deps := range g.deps {
		waiting[node] = len(deps)
		for _, dep := range deps {
			waiters[dep] = append(waiters[dep], node)
		}
		if len(deps) == 0 {
			ready = append(ready, node)
		}
	}
	free := make([]bool, len(g.nodes))
	for len(ready) > 0 {
		node := ready[len(ready)-1]
		ready = ready[:len(ready)-1]
		free[node] = true
		for _, waiter := range waiters[node] {
			if waiting[waiter]--; waiting[waiter] == 0 {
				ready = append(ready, waiter)
			}
		}
	}
	return free
}

// waitReasons adds to found the refusals of R14 for waits that form a cycle in p, its roles as
// roles gives them: first each step that attests a task that merges by itself while its task needs,
// directly or through other tasks, a task whose start waits for that merge (the case R14 names),
// and, where the plan holds none, one cycle of waits for each set of waits that wait for each other
// (cycleReasons). A plan with a cycle of the first kind holds one of the second kind too, which the
// first names better, so the owner who removes the first reads any other cycle in the answer to the
// next version. Validate reads the waits only of a plan whose needs name tasks and form no cycle.
func waitReasons(p Plan, roles map[string]RoleDef, found *reasons) {
	g := newWaitGraph(p, roles)
	free := g.released()
	stuck := false
	for _, released := range free {
		stuck = stuck || !released
	}
	if !stuck {
		return
	}
	if g.attesterReasons(p, free, found) {
		return
	}
	g.cycleReasons(p, free, found)
}

// attesterReasons adds to found a reason for each step of a task t that attests a task a that
// merges by itself, where t needs, directly or through other tasks, a task w that needs a and
// does not attest it, so w starts only once a's merge is on main: a's merge waits for t's step,
// which waits for t's start, which waits for w. It answers whether it added one.
func (g *waitGraph) attesterReasons(p Plan, free []bool, found *reasons) bool {
	dependents := make([][]int, len(p.Tasks))
	for i, needs := range g.needs {
		for _, j := range needs {
			dependents[j] = append(dependents[j], i)
		}
	}
	waitingOn := map[int][]bool{} // for each merging task a, each task that needs a waiter of a's merge
	added := false
	for t := range p.Tasks {
		for s, attests := range g.attesting[t] {
			if !attests || free[g.report(t, s)] {
				continue
			}
			for _, a := range g.targets[t] {
				if a == t || !g.merges[a] || free[g.node(waitMerge, a)] {
					continue
				}
				reach, ok := waitingOn[a]
				if !ok {
					reach = g.needsAWaiter(a, dependents)
					waitingOn[a] = reach
				}
				if !reach[t] {
					continue
				}
				added = true
				found.add(waitsAttester, p.Tasks[t].ID, func() string {
					path := g.pathToWaiter(t, a)
					return fmt.Sprintf("step %d of task %s attests task %s, which merges by itself, and task %s needs %s, which starts only once the merge of %s is on main: "+
						"that merge waits for step %d of task %s, and that step waits for the merge.",
						s+1, p.Tasks[t].ID, p.Tasks[a].ID, p.Tasks[t].ID, needPathOf(p, path[1:]), p.Tasks[a].ID, s+1, p.Tasks[t].ID)
				})
			}
		}
	}
	return added
}

// waiterOf says whether w starts only once a's merge is on main: w needs a, which merges by
// itself, and does not attest it.
func (g *waitGraph) waiterOf(w, a int) bool {
	if !g.merges[a] || g.attests(w, a) {
		return false
	}
	for _, j := range g.needs[w] {
		if j == a {
			return true
		}
	}
	return false
}

// needsAWaiter is, for each task, whether it needs, directly or through other tasks, a task that
// starts only once a's merge is on main (waiterOf): the dependents of those tasks, found once for
// a by a walk of the needs backwards.
func (g *waitGraph) needsAWaiter(a int, dependents [][]int) []bool {
	reach := make([]bool, len(g.needs))
	var stack []int
	for w := range g.needs {
		if g.waiterOf(w, a) {
			stack = append(stack, dependents[w]...)
		}
	}
	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if reach[t] {
			continue
		}
		reach[t] = true
		stack = append(stack, dependents[t]...)
	}
	return reach
}

// pathToWaiter is the shortest chain of needs from t to a task that starts only once a's merge is
// on main (waiterOf), t first, found breadth first with each task's needs in its block's order.
func (g *waitGraph) pathToWaiter(t, a int) []int {
	parent := map[int]int{t: t}
	queue := []int{t}
	for head := 0; head < len(queue); head++ {
		at := queue[head]
		for _, j := range g.needs[at] {
			if _, seen := parent[j]; seen {
				continue
			}
			parent[j] = at
			if g.waiterOf(j, a) {
				path := []int{j}
				for path[len(path)-1] != t {
					path = append(path, parent[path[len(path)-1]])
				}
				for i, k := 0, len(path)-1; i < k; i, k = i+1, k-1 {
					path[i], path[k] = path[k], path[i]
				}
				return path
			}
			queue = append(queue, j)
		}
	}
	panic(fmt.Sprintf("plan: task %d needs no waiter of the merge of task %d", t, a))
}

// needPathOf is a chain of needs as a reason writes it: "task c, which needs task b" for c then b,
// with the tasks past the first MostReasons counted before the last.
func needPathOf(p Plan, path []int) string {
	words := make([]string, 0, MostReasons+1)
	for i, task := range path {
		if i == MostReasons-1 && len(path) > MostReasons {
			words = append(words, fmt.Sprintf("%d more tasks", len(path)-i-1))
			words = append(words, "task "+p.Tasks[path[len(path)-1]].ID)
			break
		}
		words = append(words, "task "+p.Tasks[task].ID)
	}
	return strings.Join(words, ", which needs ")
}

// cycleReasons adds to found one cycle of waits for each walk that closes one: from each node that
// is not released, in the graph's order, it follows the first wait that is not released either, as
// each such node has one, until the walk meets a node of its own (a cycle, named) or of an earlier
// walk (none). Each node joins one walk, so the walks take time linear in the graph.
func (g *waitGraph) cycleReasons(p Plan, free []bool, found *reasons) {
	walked := make([]int, len(g.nodes)) // 0 unwalked, else the walk's number
	for root := range g.nodes {
		if free[root] || walked[root] != 0 {
			continue
		}
		var path []int
		at := root
		for walked[at] == 0 {
			walked[at] = root + 1
			path = append(path, at)
			for _, dep := range g.deps[at] {
				if !free[dep] {
					at = dep
					break
				}
			}
		}
		if walked[at] != root+1 {
			continue
		}
		start := 0
		for path[start] != at {
			start++
		}
		var events []waitNode
		for _, node := range path[start:] {
			if kind := g.nodes[node].kind; kind != waitAttested && kind != waitBuiltOn {
				events = append(events, g.nodes[node])
			}
		}
		first := 0
		for i, e := range events {
			if before(e, events[first]) {
				first = i
			}
		}
		events = slices.Concat(events[first:], events[:first])
		found.add(waitsCycle, p.Tasks[events[0].task].ID, func() string {
			return "the waits of the plan form a cycle, so none of them ends: " + waitChainOf(p, events) + "."
		})
	}
}

// before orders the events of a cycle as a reason names them from: by task, then kind, then step.
func before(a, b waitNode) bool {
	if a.task != b.task {
		return a.task < b.task
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	return a.step < b.step
}

// waitChainOf is a cycle of events as a reason writes it, each waiting for the next and the last
// for the first, with the events past the first MostReasons counted. A cycle holds two events at
// least: each wait between two tasks starts at a start or ends at a report (waitGraph).
func waitChainOf(p Plan, events []waitNode) string {
	first := eventWords(p, events[0])
	var chain strings.Builder
	chain.WriteString(first + " waits for " + eventWords(p, events[1]))
	for i, e := range events[2:] {
		if i+2 == MostReasons {
			fmt.Fprintf(&chain, ", which waits through %d more events", len(events)-MostReasons)
			break
		}
		chain.WriteString(", which waits for " + eventWords(p, e))
	}
	chain.WriteString(", which waits for " + first)
	return chain.String()
}

// eventWords names an event of the waits.
func eventWords(p Plan, e waitNode) string {
	id := p.Tasks[e.task].ID
	switch e.kind {
	case waitStart:
		return "the start of task " + id
	case waitReport:
		return fmt.Sprintf("the report of step %d of task %s", e.step+1, id)
	case waitLast:
		return "the pass of the last step of task " + id
	case waitFinish:
		return "the finish of task " + id
	}
	return "the merge of task " + id
}
