package plan

import (
	"fmt"
	"math/bits"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/workflow/attesttarget"
)

type attestationDirection bool

const (
	towardAttestedWork attestationDirection = false
	towardAttesters    attestationDirection = true
)

type attestationGraph struct {
	edges   [][]int
	origins map[int]int
}

func attestationTaskIndex(tasks []Task) map[string]int {
	at := make(map[string]int, len(tasks))
	for i, task := range tasks {
		at[task.ID] = i
	}
	return at
}

func attestationEdges(tasks []Task, implements []bool, at map[string]int, direction attestationDirection) attestationGraph {
	if at == nil {
		at = attestationTaskIndex(tasks)
	}
	g := attestationGraph{edges: make([][]int, len(tasks))}
	add := func(from, to int) {
		if direction == towardAttesters {
			from, to = to, from
		}
		g.edges[from] = append(g.edges[from], to)
	}
	for i, task := range tasks {
		selection := attesttarget.Select(implements[i], task.Attests)
		if selection == attesttarget.OwnWork {
			continue
		}
		for _, need := range task.Needs {
			if j, ok := at[need]; ok {
				add(i, j)
			}
		}
		if selection != attesttarget.Explicit {
			continue
		}
		if g.origins == nil {
			g.origins = make(map[int]int)
		}
		origin := len(g.edges)
		g.edges = append(g.edges, nil)
		g.origins[i] = origin
		knownTargets := func(yield func(string) bool) {
			for _, id := range task.Attests {
				if _, known := at[id]; known && !yield(id) {
					return
				}
			}
		}
		for _, id := range attesttarget.Direct(task.ID, implements[i], task.Attests, task.Needs, knownTargets) {
			// An explicit target must not open an inherited walk through its needs.
			if j := at[id]; implements[j] {
				add(origin, j)
			}
		}
	}
	return g
}

func (g attestationGraph) origin(i int) int {
	if node, ok := g.origins[i]; ok {
		return node
	}
	return i
}

func (g attestationGraph) reversed() attestationGraph {
	reverse := attestationGraph{edges: make([][]int, len(g.edges)), origins: g.origins}
	for from, targets := range g.edges {
		for _, to := range targets {
			reverse.edges[to] = append(reverse.edges[to], from)
		}
	}
	return reverse
}

type attestationWalk struct {
	attestationGraph
	seen    []int
	source  []int
	walk    int
	pending []int
}

func newAttestationWalk(g attestationGraph) attestationWalk {
	return attestationWalk{attestationGraph: g, seen: make([]int, len(g.edges)), source: make([]int, len(g.edges))}
}

func (w *attestationWalk) queueUnseen(task, source int) {
	if w.seen[task] != w.walk {
		w.seen[task], w.source[task] = w.walk, source
		w.pending = append(w.pending, task)
	}
}

func (w *attestationWalk) from(roots []int) {
	w.walk++
	for _, root := range roots {
		w.queueUnseen(root, root)
	}
	for len(w.pending) > 0 {
		i := w.pending[len(w.pending)-1]
		w.pending = w.pending[:len(w.pending)-1]
		for _, j := range w.edges[i] {
			w.queueUnseen(j, w.source[i])
		}
	}
}

func (w *attestationWalk) reached(i int) bool {
	return w.walk != 0 && w.seen[i] == w.walk
}

func (w *attestationWalk) target(i int, tasks []Task) string {
	if w.reached(i) {
		return tasks[w.source[i]].ID
	}
	return ""
}

func (w *attestationWalk) keepReached(reachable *attestationWalk) {
	for i, edges := range w.edges {
		if !reachable.reached(i) {
			w.edges[i] = nil
			continue
		}
		w.edges[i] = slices.DeleteFunc(edges, func(next int) bool { return !reachable.reached(next) })
	}
}

type attestationCheck struct {
	task, place             int
	keyTarget, doneTarget   string
	sharedKey, heldAttester bool
}

type attestationMasks struct {
	edges       [][]int
	component   []int
	first, next []int
	reached     []uint64
}

func newAttestationMasks(edges [][]int) attestationMasks {
	component, count := components(edges)
	// Link each component's tasks using one-based indices so zero means the end of the list.
	first, next := make([]int, count), make([]int, len(edges))
	for i, c := range component {
		next[i], first[c] = first[c], i+1
	}
	return attestationMasks{
		edges: edges, component: component, first: first, next: next, reached: make([]uint64, count),
	}
}

func (m attestationMasks) seed(task, bit int) {
	m.reached[m.component[task]] |= uint64(1) << bit
}

func (m attestationMasks) at(task int) uint64 {
	return m.reached[m.component[task]]
}

func (m attestationMasks) spread() {
	for c := len(m.reached) - 1; c >= 0; c-- {
		mask := m.reached[c]
		if mask == 0 {
			continue
		}
		for task := m.first[c]; task != 0; task = m.next[task-1] {
			for _, attester := range m.edges[task-1] {
				m.reached[m.component[attester]] |= mask
			}
		}
	}
}

// findSharedKeys propagates one word of implementation keys per pass, so even when all keyed
// attesters depend on the same chain, a pass visits each edge only once.
func findSharedKeys(g attestationGraph, makers, byKey map[string][]int, checks []attestationCheck) {
	masks := newAttestationMasks(g.edges)
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	const batchSize = 64
	for batch := range slices.Chunk(keys, batchSize) {
		clear(masks.reached)
		for bit, key := range batch {
			for _, i := range makers[key] {
				masks.seed(i, bit)
			}
		}
		masks.spread()
		for bit, key := range batch {
			for _, i := range byKey[key] {
				checks[i].sharedKey = masks.at(g.origin(checks[i].task))&(uint64(1)<<bit) != 0
			}
		}
	}
}

func findNewDoneInputs(walk *attestationWalk, tasks []Task, held AttestationStanding, roots, checkIDs []int, checks []attestationCheck) {
	walk.from(roots)
	compare := checkIDs[:0]
	for _, i := range checkIDs {
		check := &checks[i]
		node := walk.origin(check.task)
		if !check.heldAttester {
			check.doneTarget = walk.target(node, tasks)
		} else if walk.reached(node) {
			compare = append(compare, i)
		}
	}
	if len(compare) == 0 {
		return
	}

	heldAt := make(map[string]int, len(held.Tasks))
	heldImplements := make([]bool, len(held.Tasks))
	for i, task := range held.Tasks {
		heldAt[task.ID] = i
		heldImplements[i] = lastImplementation(held.Steps[task.ID]) != -1
	}
	heldGraph := attestationEdges(held.Tasks, heldImplements, heldAt, towardAttesters)
	previous := newAttestationMasks(heldGraph.edges)
	current := newAttestationMasks(walk.edges)
	// A bit names the same done task in both versions. Compare newest witnesses first so a
	// refusal names the last reachable target in plan order, as the walk would.
	const batchSize = 64
	for end := len(roots); end > 0 && len(compare) != 0; {
		start := max(end-batchSize, 0)
		batch := roots[start:end]
		end = start
		clear(current.reached)
		clear(previous.reached)
		for bit, root := range batch {
			current.seed(root, bit)
			if old, ok := heldAt[tasks[root].ID]; ok && heldImplements[old] {
				previous.seed(old, bit)
			}
		}
		current.spread()
		previous.spread()
		remaining := compare[:0]
		for _, i := range compare {
			check := &checks[i]
			old := heldAt[tasks[check.task].ID]
			if added := current.at(walk.origin(check.task)) &^ previous.at(heldGraph.origin(old)); added != 0 {
				check.doneTarget = tasks[batch[bits.Len64(added)-1]].ID
			} else {
				remaining = append(remaining, i)
			}
		}
		compare = remaining
	}
}

func lastImplementation(steps []AttestationStep) int {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Type == TypeImplementation {
			return i
		}
	}
	return -1
}

// AttestationStep records the type the effective step runs with, which can differ from the
// deployment's current type for a step the version keeps.
type AttestationStep struct {
	Step
	Type Type
}

// AttestationStanding is the effective plan in force. The next version cannot change the steps
// of Unchangeable tasks. Those steps are not checked again, but their work remains an input.
type AttestationStanding struct {
	Tasks        []Task
	Steps        map[string][]AttestationStep
	Done         map[string]bool
	Unchangeable map[string]bool
}

// DefaultAttesterRefusals checks the keys of a project's configured default steps before the
// daemon can use them for an issue that has no owner's plan.
func DefaultAttesterRefusals(steps []Step, d Deployment) []Refusal {
	run := make([]AttestationStep, len(steps))
	for i, step := range steps {
		run[i] = AttestationStep{Step: step, Type: d.Roles[step.Role].Type}
	}
	return AttestationRefusals([]Task{{ID: DefaultTask}}, map[string][]AttestationStep{DefaultTask: run}, AttestationStanding{})
}

// AttestationRefusals checks the steps the version would store, not just the steps named in its
// document. A later version uses the held plan to distinguish old attestation inputs from new ones.
func AttestationRefusals(tasks []Task, effective map[string][]AttestationStep, held AttestationStanding) []Refusal {
	var found reasons
	last := make([]int, len(tasks))
	implements := make([]bool, len(tasks))
	makers := map[string][]int{}
	var doneRoots []int
	for i, task := range tasks {
		last[i] = -1
		for n, step := range effective[task.ID] {
			if step.Type == TypeImplementation {
				last[i], implements[i] = n, true
				if step.Key != "" {
					makers[step.Key] = append(makers[step.Key], i)
				}
			}
		}
		if implements[i] && held.Done[task.ID] {
			doneRoots = append(doneRoots, i)
		}
	}
	at := checkExplicitAttestationTargets(&found, tasks, implements, held)
	if len(makers) == 0 && len(doneRoots) == 0 {
		return found.refusals()
	}

	var checks []attestationCheck
	byKey := map[string][]int{}
	var doneChecks, keyedTasks []int
	type occurrence struct {
		role string
		at   int
	}
	heldAttesters := map[occurrence]bool{}
	occurrences := map[string]int{}
	for i, task := range tasks {
		if held.Unchangeable[task.ID] {
			continue
		}
		if len(doneRoots) != 0 {
			clear(heldAttesters)
			clear(occurrences)
			old := held.Steps[task.ID]
			last := lastImplementation(old)
			for n, step := range old {
				occurrences[step.Role]++
				if n > last && StepAttests(step.Step, step.Type) {
					heldAttesters[occurrence{step.Role, occurrences[step.Role]}] = true
				}
			}
			clear(occurrences)
		}
		for n, step := range effective[task.ID] {
			if len(doneRoots) != 0 {
				occurrences[step.Role]++
			}
			if n <= last[i] || !StepAttests(step.Step, step.Type) {
				continue
			}
			checkKey := len(makers[step.Key]) != 0
			checkDone := len(doneRoots) != 0
			if !checkKey && !checkDone {
				continue
			}
			check := len(checks)
			a := attestationCheck{task: i, place: n}
			if checkDone {
				a.heldAttester = heldAttesters[occurrence{step.Role, occurrences[step.Role]}]
				doneChecks = append(doneChecks, check)
			}
			checks = append(checks, a)
			if implements[i] {
				if _, sameKey := slices.BinarySearch(makers[step.Key], i); sameKey {
					checks[check].keyTarget = task.ID
				}
				continue
			}
			if checkKey {
				byKey[step.Key] = append(byKey[step.Key], check)
				if len(keyedTasks) == 0 || keyedTasks[len(keyedTasks)-1] != i {
					keyedTasks = append(keyedTasks, i)
				}
			}
		}
	}
	if len(checks) == 0 {
		return found.refusals()
	}

	// Walking separately from each integration task would repeatedly read the same chain.
	var walk attestationWalk
	if len(doneChecks) != 0 || len(byKey) != 0 {
		walk = newAttestationWalk(attestationEdges(tasks, implements, at, towardAttesters))
	}
	if len(doneChecks) != 0 {
		findNewDoneInputs(&walk, tasks, held, doneRoots, doneChecks, checks)
	}
	if len(keyedTasks) != 0 {
		// Every path that can name a witness for a keyed attester stays inside this set.
		reachable := newAttestationWalk(walk.reversed())
		for i, task := range keyedTasks {
			keyedTasks[i] = reachable.origin(task)
		}
		reachable.from(keyedTasks)
		walk.keepReached(&reachable)
		findSharedKeys(walk.attestationGraph, makers, byKey, checks)
	}
	for i := range checks {
		a := &checks[i]
		task := tasks[a.task].ID
		step := effective[task][a.place]
		if a.keyTarget != "" || a.sharedKey {
			found.add(attesterKey, task, func() string {
				// Only the named reasons need a witness. Retain the traversal's choice of
				// target when more than one implementation uses the same key.
				if a.keyTarget == "" {
					walk.from(makers[step.Key])
					for _, j := range byKey[step.Key] {
						checks[j].keyTarget = walk.target(walk.origin(checks[j].task), tasks)
					}
				}
				return fmt.Sprintf("step %d of task %s (%s) attests task %s and uses the same key %s as an implementation step of that task. Use a different key or leave the key empty.",
					a.place+1, task, quoted(step.String()), a.keyTarget, quoted(step.Key))
			})
		}
		if a.doneTarget != "" {
			found.add(attesterOfDone, task, func() string {
				return fmt.Sprintf("step %d of task %s (%s) newly attests task %s, which is done. A later version cannot add an attester of a done task.",
					a.place+1, task, quoted(step.String()), a.doneTarget)
			})
		}
	}
	return found.refusals()
}

func checkExplicitAttestationTargets(found *reasons, tasks []Task, implements []bool, held AttestationStanding) map[string]int {
	var at map[string]int
	for i, task := range tasks {
		if task.Attests == nil {
			continue
		}
		unchangeable := held.Unchangeable[task.ID]
		if implements[i] {
			if unchangeable {
				continue
			}
			found.add(implementerAttests, task.ID, func() string {
				return fmt.Sprintf("task %s names attests [%s] but has an implementation step and attests its own work. Remove attests.",
					task.ID, listed(task.Attests))
			})
			continue
		}
		if len(task.Attests) == 0 {
			continue
		}
		if at == nil {
			at = attestationTaskIndex(tasks)
		}
		for _, target := range task.Attests {
			j, known := at[target]
			if !known || implements[j] {
				continue
			}
			if unchangeable {
				if lastImplementation(held.Steps[target]) != -1 {
					found.add(attestsNonImplementer, target, func() string {
						return fmt.Sprintf("task %s would have no implementation step, but task %s still attests it. Keep an implementation step in task %s.",
							target, task.ID, target)
					})
				}
				continue
			}
			found.add(attestsNonImplementer, task.ID, func() string {
				return fmt.Sprintf("task %s cannot attest task %s, which has no implementation step. Remove %s from attests.",
					task.ID, target, target)
			})
		}
	}
	return at
}
