package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/taskwork"
)

// WaitStep is a selected step with the type its plan or deployment gives it.
type WaitStep struct {
	Step
	Type Type
}

// Attests is whether the step attests the work it reads, by the rule record.AttestingStep reads a
// stored step with: a step of the type testing or review, but the acceptance and a step of the key
// owner, so a sign-off never depends on itself.
func (s WaitStep) Attests() bool {
	return s.Role != "acceptance" && !(Agent{Key: s.Key}).Owner() && (s.Type == TypeTesting || s.Type == TypeReview)
}

// SelectedWaitRefusals judges the waits of a plan already checked for ordinary needs cycles,
// with the selected types and steps, including the steps the version keeps from the store.
func SelectedWaitRefusals(tasks []Task, steps func(Task) []WaitStep) []Refusal {
	var found reasons
	waitReasons(tasks, indexedNeeds(tasks), steps, &found)
	return found.refusals()
}

type waitKind uint8

const (
	waitStart waitKind = iota
	waitReport
	waitLast
	waitFinish
	waitMerge
	// These vertices factor shared edges, not events a diagnostic names.
	waitGroup
	waitAttested
	waitBuiltOn
)

type waitEvent struct {
	kind waitKind
	task int
	step int
}

type taskWaits struct {
	start, last, finish, merge int
	attested, builtOn          int
}

type waitGraph struct {
	tasks      []Task
	needs      [][]int
	waits      []taskWaits
	events     []waitEvent
	edges      [][]int
	mergeWaits [][]int
}

func (g *waitGraph) add(task int, kind waitKind, step int, waitsFor ...int) int {
	id := len(g.events)
	g.events = append(g.events, waitEvent{kind: kind, task: task, step: step})
	g.edges = append(g.edges, waitsFor)
	return id
}

func (g *waitGraph) done(task int) int {
	t := g.waits[task]
	if t.merge >= 0 {
		return t.merge
	}
	return t.finish
}

// waitInputTask holds the selected step groups and their actual attestation targets. Its indices
// refer to the plan's task and step order; the Lean wire normalizes the task lists by ID.
type waitInputTask struct {
	task               *Task
	line               []WaitStep
	lastImplementation int
	targets            []int
	merges             bool
}

func (t waitInputTask) groupEnd(from int) int {
	to := from + 1
	for to < len(t.line) && t.line[to].Together {
		to++
	}
	return to
}

func (t waitInputTask) reportTargets(p int) []int {
	if p >= t.lastImplementation && t.line[p].Attests() {
		return t.targets
	}
	return nil
}

func resolveWaits(tasks []Task, needs [][]int, stepsOf func(Task) []WaitStep) []waitInputTask {
	input := make([]waitInputTask, len(tasks))
	needed := neededIDs(tasks)
	for i := range tasks {
		in := &input[i]
		in.task = &tasks[i]
		in.line, in.lastImplementation = stepsOf(tasks[i]), -1
		for p, step := range in.line {
			if step.Type == TypeImplementation {
				in.lastImplementation = p
			}
		}
	}
	work := taskwork.New(input, func(in *waitInputTask) string { return in.task.ID }, func(in *waitInputTask) ([]string, bool) {
		return in.task.Needs, len(in.line) == 0 || in.lastImplementation >= 0
	})
	for i := range input {
		in := &input[i]
		in.merges = TaskMerges(*in.task, needed[in.task.ID], work.HasWork(in))
	}
	seen := make([]int, len(tasks))
	var queue []int
	for i := range input {
		in := &input[i]
		if slices.ContainsFunc(in.line, WaitStep.Attests) {
			if in.lastImplementation < 0 {
				in.targets, queue = waitImplementationInputs(i, input, needs, seen, queue)
			} else {
				in.targets = []int{i}
			}
		}
	}
	return input
}

func newWaitGraph(tasks []Task, needs [][]int, input []waitInputTask) waitGraph {
	g := waitGraph{tasks: tasks, needs: needs, waits: make([]taskWaits, len(tasks)), mergeWaits: make([][]int, len(tasks))}
	for i, in := range input {
		w := &g.waits[i]
		w.start = g.add(i, waitStart, 0)
		w.last = g.add(i, waitLast, 0)
		w.finish = g.add(i, waitFinish, 0, w.last)
		w.merge = -1
		if in.merges {
			w.merge = g.add(i, waitMerge, 0, w.finish)
		}
		w.attested = g.add(i, waitAttested, 0)
		w.builtOn = g.add(i, waitBuiltOn, 0)
		g.edges[w.finish] = append(g.edges[w.finish], w.attested, w.builtOn)
	}
	attestsAt := make([]int, len(tasks))
	for i, in := range input {
		w := &g.waits[i]
		previous := w.start
		for from := 0; from < len(in.line); {
			to := in.groupEnd(from)
			group := -1
			if to-from > 1 {
				group = g.add(i, waitGroup, 0)
			}
			for p := from; p < to; p++ {
				report := g.add(i, waitReport, p+1, previous)
				if to-from > 1 {
					g.edges[group] = append(g.edges[group], report)
				} else {
					group = report
				}
				for _, target := range in.reportTargets(p) {
					a := g.waits[target].attested
					g.edges[a] = append(g.edges[a], report)
				}
			}
			previous, from = group, to
		}
		g.edges[w.last] = append(g.edges[w.last], previous)
		for _, target := range in.targets {
			attestsAt[target] = i + 1
			if target != i {
				g.edges[w.finish] = append(g.edges[w.finish], g.done(target))
			}
		}
		for _, j := range g.needs[i] {
			input := g.waits[j]
			startAfter := input.last
			if input.merge >= 0 && attestsAt[j] != i+1 {
				startAfter = input.merge
				g.mergeWaits[j] = append(g.mergeWaits[j], i)
			}
			g.edges[w.start] = append(g.edges[w.start], startAfter)
			g.edges[w.builtOn] = append(g.edges[w.builtOn], input.attested, input.builtOn)
			if w.merge >= 0 {
				g.edges[w.merge] = append(g.edges[w.merge], g.done(j))
			}
		}
	}
	return g
}

func waitImplementationInputs(task int, input []waitInputTask, needs [][]int, seen, queue []int) ([]int, []int) {
	stamp := task + 1
	queue = append(queue[:0], needs[task]...)
	var inputs []int
	for head := 0; head < len(queue); head++ {
		i := queue[head]
		if seen[i] == stamp {
			continue
		}
		seen[i] = stamp
		if input[i].lastImplementation >= 0 {
			inputs = append(inputs, i)
		} else {
			queue = append(queue, needs[i]...)
		}
	}
	return inputs, queue
}

func waitReasons(tasks []Task, needs [][]int, stepsOf func(Task) []WaitStep, found *reasons) {
	if len(tasks) < 2 {
		return
	}
	g := newWaitGraph(tasks, needs, resolveWaits(tasks, needs, stepsOf))
	component, count := components(g.edges)
	first, members := make([]int, count), make([]int, count)
	for at, event := range g.events {
		c := component[at]
		if members[c] == 0 || g.before(event, g.events[first[c]]) {
			first[c] = at
		}
		members[c]++
	}
	g.attesterReasons(component, members, found)
	parent := make([]int, len(g.events))
	for i := range parent {
		parent[i] = -1
	}
	for c, root := range first {
		if members[c] > 1 {
			found.add(waitsCycle, g.tasks[g.events[root].task].ID, func() string {
				return g.cycleReason(cycleFrom(g.edges, component, parent, root))
			})
		}
	}
}

func (g *waitGraph) before(a, b waitEvent) bool {
	if a.kind >= waitGroup || b.kind >= waitGroup {
		return a.kind < b.kind
	}
	if a.task != b.task {
		return g.tasks[a.task].ID < g.tasks[b.task].ID
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	return a.step < b.step
}

func (g *waitGraph) attesterReasons(component, members []int, found *reasons) {
	var dependents [][]int
	var toward, queue []int
	for target, w := range g.waits {
		if w.merge < 0 || members[component[w.merge]] == 1 || len(g.mergeWaits[target]) == 0 || len(g.edges[w.attested]) == 0 {
			continue
		}
		if dependents == nil {
			dependents, toward = make([][]int, len(g.tasks)), make([]int, len(g.tasks))
			for task, needs := range g.needs {
				for _, need := range needs {
					dependents[need] = append(dependents[need], task)
				}
			}
		}
		queue = append(queue[:0], g.mergeWaits[target]...)
		for _, waiter := range queue {
			toward[waiter] = waiter + 1
		}
		for head := 0; head < len(queue); head++ {
			at := queue[head]
			for _, dependent := range dependents[at] {
				if toward[dependent] == 0 {
					toward[dependent] = at + 1
					queue = append(queue, dependent)
				}
			}
		}
		for _, report := range g.edges[w.attested] {
			event := g.events[report]
			if event.task == target || toward[event.task] == 0 {
				continue
			}
			name := g.tasks[event.task].ID
			found.add(waitsAttester, name, func() string {
				input := g.tasks[target].ID
				return fmt.Sprintf("step %d of task %s attests task %s, which merges by itself, and task %s needs %s, which starts only once the merge of %s is on main: that merge waits for step %d of task %s, and that step waits for the merge.",
					event.step, name, input, name, g.waiterPath(event.task, toward), input, event.step, name)
			})
		}
		for _, task := range queue {
			toward[task] = 0
		}
	}
}

func (g *waitGraph) waiterPath(from int, toward []int) string {
	var path []string
	at := toward[from] - 1
	for steps := 0; ; steps++ {
		if steps < MostReasons || toward[at] == at+1 {
			path = append(path, "task "+g.tasks[at].ID)
		} else if steps == MostReasons {
			path = append(path, "more tasks")
		}
		if toward[at] == at+1 {
			return strings.Join(path, ", which needs ")
		}
		at = toward[at] - 1
	}
}

func (g *waitGraph) cycleReason(path []int) string {
	var chain strings.Builder
	chain.WriteString("the waits of the plan form a cycle: ")
	shown := 0
	for _, node := range path {
		event := g.events[node]
		if event.kind >= waitGroup {
			continue
		}
		if shown == MostReasons {
			chain.WriteString(", which waits through more events")
			break
		}
		if shown == 1 {
			chain.WriteString(" waits for ")
		} else if shown > 1 {
			chain.WriteString(", which waits for ")
		}
		chain.WriteString(g.eventWords(event))
		shown++
	}
	chain.WriteString(", which waits for ")
	chain.WriteString(g.eventWords(g.events[path[0]]))
	chain.WriteByte('.')
	return chain.String()
}

func (g *waitGraph) eventWords(event waitEvent) string {
	id := g.tasks[event.task].ID
	switch event.kind {
	case waitStart:
		return "the start of task " + id
	case waitReport:
		return fmt.Sprintf("the report of step %d of task %s", event.step, id)
	case waitLast:
		return "the pass of the last step of task " + id
	case waitFinish:
		return "the finish of task " + id
	default:
		return "the merge of task " + id
	}
}
