package plan

import (
	"fmt"
	"maps"
	"math/bits"
	"slices"
)

// waits is the tasks of a plan as the rule of a task's start and end reads them: a task starts once
// each task it needs is done and, for a part, once its task has started (it stands at its parts),
// and a task is done only after it started and each of its parts is done. A need is a task id
// (FromBlocks); one that names no task of the plan is Validate's to refuse, and waits on nothing.
//
// An owner or a sub-owner writes the plan, and register_plan checks it with no deadline of its own,
// so no climb here walks the whole nesting once for each task or each need: parts nest as deep as
// the plan has tasks, and a walk up the whole nesting for each need costs the depth times the
// needs. names is each task id in id order, then each PartOf that names no task of the plan, in id
// order, which the rule reads as a task with no needs and no task above it; at is each name's index
// in names. up[k][i] is the index of the name 2^k steps above name i through PartOf, -1 above the
// top, and depth[i] the count of names above name i, so holds and outsideOf climb the nesting by
// halves: for a plan of T tasks the index holds O(T log T) entries, and each climb reads O(log T)
// of them.
type waits struct {
	ids   []string
	task  map[string]Task
	parts map[string][]string
	names []string
	at    map[string]int
	up    [][]int
	depth []int
}

// newWaits is the waits of tasks, their ids and each task's parts in id order, with the index of
// the nesting that holds and outsideOf climb. Places refuses parents in a cycle; in a plan built by
// hand with a cycle of PartOf, the PartOf that closes it is read as none, so every climb ends.
func newWaits(tasks []Task) waits {
	w := waits{task: make(map[string]Task, len(tasks)), parts: map[string][]string{}}
	for _, task := range tasks {
		w.task[task.ID] = task
		if task.PartOf != "" {
			w.parts[task.PartOf] = append(w.parts[task.PartOf], task.ID)
		}
	}
	for _, parts := range w.parts {
		slices.Sort(parts)
	}
	w.ids = slices.Sorted(maps.Keys(w.task))
	w.names = slices.Clone(w.ids)
	for _, of := range slices.Sorted(maps.Keys(w.parts)) {
		if _, known := w.task[of]; !known {
			w.names = append(w.names, of)
		}
	}
	w.at = make(map[string]int, len(w.names))
	for i, name := range w.names {
		w.at[name] = i
	}
	parent := make([]int, len(w.names))
	for i, name := range w.names {
		parent[i] = -1
		if of := w.task[name].PartOf; of != "" {
			parent[i] = w.at[of]
		}
	}
	// Each name's depth, by one walk up from it to a name whose depth is known, so each name is
	// walked once. A name met twice on one walk closes a cycle of PartOf, cut at the last name of
	// the walk.
	w.depth = make([]int, len(w.names))
	for i := range w.depth {
		w.depth[i] = -1
	}
	onWalk := make([]bool, len(w.names))
	var walk []int
	for i := range w.names {
		walk = walk[:0]
		at := i
		for at >= 0 && w.depth[at] < 0 && !onWalk[at] {
			onWalk[at] = true
			walk = append(walk, at)
			at = parent[at]
		}
		if at >= 0 && onWalk[at] {
			parent[walk[len(walk)-1]], at = -1, -1
		}
		depth := -1
		if at >= 0 {
			depth = w.depth[at]
		}
		for j := len(walk) - 1; j >= 0; j-- {
			depth++
			w.depth[walk[j]], onWalk[walk[j]] = depth, false
		}
	}
	w.up = [][]int{parent}
	for k := 1; k < bits.Len(uint(len(w.names))); k++ {
		half, up := w.up[k-1], make([]int, len(w.names))
		for i, above := range half {
			up[i] = -1
			if above >= 0 {
				up[i] = half[above]
			}
		}
		w.up = append(w.up, up)
	}
	return w
}

// climb is the index of the name steps above name i, -1 where the nesting above i holds fewer.
func (w waits) climb(i, steps int) int {
	for k := 0; steps > 0 && i >= 0 && k < len(w.up); k++ {
		if steps&1 == 1 {
			i = w.up[k][i]
		}
		steps >>= 1
	}
	if steps > 0 {
		return -1
	}
	return i
}

// holds says whether task holds id: id is task, or a part of it, directly or through its tasks.
func (w waits) holds(task, id string) bool {
	if id == task {
		return true
	}
	t, known := w.at[task]
	i, ok := w.at[id]
	if !known || !ok || w.depth[i] <= w.depth[t] {
		return false
	}
	return w.climb(i, w.depth[i]-w.depth[t]) == t
}

// outsideOf is the task that id stands outside where its need need is a part of it: the outermost
// task above need that does not hold id. ok is false where need is no part, or where each task
// above need holds id. A task holds id where it is id or a task above id, so the tasks above need
// that hold id are the tasks above both, the outermost ones, and the task sought is the one just
// below the lowest of those on need's side, or the top of need's nesting where no task is above
// both. One climb finds it by halves, as the lowest task above two names is found: need's task at
// id's depth, then both climbed together while the tasks above them differ. Each step reads the
// index once, with no test of holds inside it, so a need costs O(log T) for a plan of T tasks,
// where a test of holds at each step of the climb cost O(log² T).
func (w waits) outsideOf(id, need string) (string, bool) {
	from, known := w.at[need]
	to, ok := w.at[id]
	if !known || !ok {
		return "", false
	}
	a, b := from, to
	if below := w.depth[a] - w.depth[b]; below > 0 {
		lifted := w.climb(a, below)
		if lifted == b {
			// id is above need, so the task sought is the one just below id on need's side: none
			// where that is need itself, a part of id.
			if below == 1 {
				return "", false
			}
			return w.names[w.climb(a, below-1)], true
		}
		a = lifted
	} else if below < 0 {
		b = w.climb(b, -below)
	}
	if a == b {
		// need is id or a task above it, so each task above need holds id.
		return "", false
	}
	for k := len(w.up) - 1; k >= 0; k-- {
		if x, y := w.up[k][a], w.up[k][b]; x != y {
			a, b = x, y
		}
	}
	if a == from {
		return "", false
	}
	return w.names[a], true
}

// partOfAnother is the reason of id's need need where need is a part of another task, which no task
// needs: need is a part (its PartOf is not ""), and not of the task id is a part of (a sibling) nor
// of id itself. A need of a task that id is a part of, directly or through its tasks, is left to
// the waits (needReasons), with S3's reason of that need. A task outside the task need is a part of
// needs the whole task, named at the outermost task above need that does not hold id (outsideOf);
// a part whose task stands under that task needs only the other parts of its own task, or a whole
// task of the top level. ok is false for each other need.
func (w waits) partOfAnother(id, need string) (string, bool) {
	of := w.task[need].PartOf
	if of == "" || of == w.task[id].PartOf || of == id || w.holds(need, id) {
		return "", false
	}
	if outside, ok := w.outsideOf(id, need); ok {
		return fmt.Sprintf("task %s needs %s, a part of task %s: a task outside %s needs the whole task %s, and no part of it.", id, need, outside, outside, outside), true
	}
	return fmt.Sprintf("task %s needs %s, a part of task %s: a part needs only the other parts of its own task, or a whole task of the top level.", id, need, of), true
}

// waitNode is one moment of a task the rule of its start and end reads: its start, or its end.
type waitNode struct {
	task  string
	start bool
}

// waitEdge is one need of a plan: the task, and the task it needs.
type waitEdge = [2]string

// node is the index of a moment among the moments of names: twice its task's index for its end,
// and one more for its start. ok is false for a task that is no name.
func (w waits) node(n waitNode) (int, bool) {
	i, ok := w.at[n.task]
	if n.start {
		return 2*i + 1, ok
	}
	return 2 * i, ok
}

// next is each moment node waits for. cut are the needs left out, each refused by another cause.
// The end of a task waits for its start and for the end of each of its parts, in id order; the
// start of a task waits for the end of each task it needs, in its block's order, and the start of a
// part for the start of its task.
func (w waits) next(node waitNode, cut map[waitEdge]bool) []waitNode {
	if !node.start {
		nodes := []waitNode{{node.task, true}}
		for _, part := range w.parts[node.task] {
			nodes = append(nodes, waitNode{part, false})
		}
		return nodes
	}
	var nodes []waitNode
	for _, need := range w.task[node.task].Needs {
		if _, known := w.task[need]; known && !cut[waitEdge{node.task, need}] {
			nodes = append(nodes, waitNode{need, false})
		}
	}
	if of := w.task[node.task].PartOf; of != "" {
		nodes = append(nodes, waitNode{of, true})
	}
	return nodes
}

// cyclesOfWaits is the strongly connected component of each moment of names (node) in the waits
// with cut left out (components): the moments that wait for each other, through needs and the
// edges of parts.
func (w waits) cyclesOfWaits(cut map[waitEdge]bool) []int {
	waitsFor := make([][]int, 2*len(w.names))
	for _, name := range w.names {
		for _, start := range []bool{false, true} {
			from, _ := w.node(waitNode{name, start})
			for _, to := range w.next(waitNode{name, start}, cut) {
				if at, ok := w.node(to); ok {
					waitsFor[from] = append(waitsFor[from], at)
				}
			}
		}
	}
	component, _ := components(waitsFor)
	return component
}

// why is the words of the wait of from for to, as a reason writes them: "" for an end's wait for
// its own start, which a reason does not need to say.
func why(from, to waitNode) string {
	switch {
	case !from.start && to.start:
		return ""
	case !from.start:
		return fmt.Sprintf("%s is done only after its part %s", from.task, to.task)
	case !to.start:
		return fmt.Sprintf("%s needs %s", from.task, to.task)
	default:
		return fmt.Sprintf("%s, a part of %s, starts only once %s has started", from.task, to.task, to.task)
	}
}

// waitPath is the fewest waits from from to to (shortestPath over next), each as the words that say
// it (why). The search keeps to the moments of component c of component (cyclesOfWaits), which
// holds both ends: every moment of a path between two moments of one component lies in it, so the
// path is the one a search of every moment finds.
func (w waits) waitPath(from, to waitNode, cut map[waitEdge]bool, component []int, c int) []string {
	inside := func(node waitNode) bool {
		at, ok := w.node(node)
		return ok && component[at] == c
	}
	path := shortestPath(from, to, func(node waitNode) []waitNode {
		return slices.DeleteFunc(w.next(node, cut), func(next waitNode) bool { return !inside(next) })
	})
	var words []string
	for i := 1; i < len(path); i++ {
		if said := why(path[i-1], path[i]); said != "" {
			words = append(words, said)
		}
	}
	return words
}

// oneComponent says whether a and b, two moments of names, lie in one component of component
// (cyclesOfWaits).
func (w waits) oneComponent(component []int, a, b waitNode) bool {
	i, _ := w.node(a)
	j, _ := w.node(b)
	return component[i] == component[j]
}

// causes says whether id's need need is a cause of needReasons' first pass, over component, the
// components of that pass's waits: one of the two tasks holds the other, or need's end waits for
// the end of the task id is a part of, which does not hold need. That task's end waits for id's end
// and id's start for need's end, by the need itself, so need's end waits for that task's end
// exactly where the two lie in one component. Each task further up holds need wherever that task
// does, since holds climbs the one chain of PartOf, and its end waits for the end of the part below
// it, so need's end waits for the end of a task further up that does not hold need only where it
// waits for the end of id's own task: that one test decides it.
func (w waits) causes(component []int, id, need string) bool {
	if w.holds(id, need) || w.holds(need, id) {
		return true
	}
	above := w.up[0][w.at[id]]
	return above >= 0 && !w.holds(w.names[above], need) && w.oneComponent(component, waitNode{need, false}, waitNode{w.names[above], false})
}

// waitReason is the reason of id's need need, which lies on a cycle of the waits less cut, whose
// components are component: S3's where need holds id, since the task is done only after each of
// its parts, else the need and the fewest waits from its end to id's start (waitPath), searched
// inside its component when the reason is written.
func (w waits) waitReason(id, need string, cut map[waitEdge]bool, component []int) func() string {
	if w.holds(need, id) {
		return func() string {
			return fmt.Sprintf("task %s needs %s, which it is a part of, and %s is done only after each of its parts.", id, need, need)
		}
	}
	return func() string {
		from := waitNode{need, false}
		at, _ := w.node(from)
		words := w.waitPath(from, waitNode{id, true}, cut, component, component[at])
		return fmt.Sprintf("task %s needs %s, which is done only after %s starts: %s.", id, need, id, wordList(words))
	}
}

// needReasons is the reason of each need that the rules of parts refuse, keyed by the task and the
// need, at most one for each need, each written only when it is called: partRefusals calls a reason
// only for the first MostReasons of its kind, which the refusal names (reasons.add), so a reason
// that names the waits holding a need back costs one search for each reason named, and none for a
// need counted alone.
//
// inChain is each need that the reason of a cycle of needs names or counts in its chain
// (partRefusals), which Validate refuses with that reason, so they get none here and are left out
// of every wait below. onCycle is each need between two tasks of one set of tasks that need each
// other (cycles), those of the chains among them: each one of them outside a chain stays in the
// waits, and gets the reason of partOfAnother or of the first pass where either refuses it.
// Then each need of a part of another task (partOfAnother) gets that reason and is left out too:
// the waits less those needs are the first pass's. Then each need of a task that is done only
// after that task itself starts, so the task never starts and the tasks above it are never done,
// in two passes:
//  1. A need that lies on a cycle of the first pass's waits and is a cause (causes): a part's need
//     of a task it is a part of, directly or through its tasks; a task's need of a part of its own,
//     which starts only once the task has started; or a part's need of a task that the task it is
//     a part of does not hold, whose end waits for that task's end.
//  2. Each other need off onCycle that lies on a cycle of the waits less the needs the first pass
//     refused too, so a plan that neither this function nor the reasons of the cycles of needs
//     answer anything for holds no task that never starts. A need of onCycle waits for its own
//     task's start through its set's needs alone, which its set's reason refuses already, so this
//     pass, which reads no part, gives it none: it would name a cycle of needs again.
//
// A task's start waits for the end of each task it needs, by the need itself, so the need lies on a
// cycle of waits exactly where its two moments lie in one strongly connected component of the
// waits. So each pass decides each need by its two components, over one computation of the
// components of its waits (cyclesOfWaits), whatever the shape of those components. For a plan of T
// tasks and N needs the check takes O((T + N) log T): the index of the nesting holds O(T log T)
// entries (newWaits); each need costs a few climbs of it, of O(log T) each (partOfAnother,
// causes); each pass's components cost O(T + N); and each reason named costs one search of a
// component, O(T + N), for at most MostReasons of them. Each need is decided by the waits of its
// pass, whatever the order of the ids: two causes whose cycles close only through each other's
// needs are both refused in the first pass, and two needs that close one cycle of the second
// pass's waits are both refused in the second.
func (w waits) needReasons(inChain, onCycle map[waitEdge]bool) map[waitEdge]func() string {
	reasons := map[waitEdge]func() string{}
	first := make(map[waitEdge]bool, len(inChain))
	maps.Copy(first, inChain)
	for _, id := range w.ids {
		for _, need := range w.task[id].Needs {
			edge := waitEdge{id, need}
			if first[edge] {
				continue
			}
			if reason, ok := w.partOfAnother(id, need); ok {
				reasons[edge] = func() string { return reason }
				first[edge] = true
			}
		}
	}
	firstComponents := w.cyclesOfWaits(first)
	second := maps.Clone(first)
	for _, id := range w.ids {
		for _, need := range w.task[id].Needs {
			edge := waitEdge{id, need}
			if _, known := w.task[need]; !known || first[edge] ||
				!w.oneComponent(firstComponents, waitNode{need, false}, waitNode{id, true}) || !w.causes(firstComponents, id, need) {
				continue
			}
			reasons[edge] = w.waitReason(id, need, first, firstComponents)
			second[edge] = true
		}
	}
	secondComponents := w.cyclesOfWaits(second)
	for _, id := range w.ids {
		for _, need := range w.task[id].Needs {
			edge := waitEdge{id, need}
			if _, known := w.task[need]; !known || second[edge] || onCycle[edge] || !w.oneComponent(secondComponents, waitNode{need, false}, waitNode{id, true}) {
				continue
			}
			reasons[edge] = w.waitReason(id, need, second, secondComponents)
		}
	}
	return reasons
}

// shortestPath is the fewest nodes from from to to, both ends included, each step from a node to
// one next answers for it, taken in next's order: from alone when it is to, and nil when no path
// leads there. needReasons walks the waits of a task's start and end with it (waits.waitPath).
func shortestPath[N comparable](from, to N, next func(N) []N) []N {
	parent := map[N]N{from: from}
	for queue := []N{from}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if at == to {
			path := []N{at}
			for at != from {
				at = parent[at]
				path = append(path, at)
			}
			slices.Reverse(path)
			return path
		}
		for _, node := range next(at) {
			if _, reached := parent[node]; !reached {
				parent[node] = at
				queue = append(queue, node)
			}
		}
	}
	return nil
}
