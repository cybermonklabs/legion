package plan

import (
	"fmt"
	"slices"
	"strings"
)

// WaitStep is a selected step with the type its plan or deployment gives it.
type WaitStep struct {
	Step
	Type Type
}

// Attests is StepAttests of the step and its type: the owner's acceptance attests nothing, so a
// sign-off never depends on itself.
func (s WaitStep) Attests() bool {
	return StepAttests(s.Step, s.Type)
}

// SelectedWaitRefusals judges the waits of a plan already checked for ordinary needs cycles,
// with the selected types and steps, including the steps the version keeps from the store.
func SelectedWaitRefusals(tasks []Task, steps func(Task) []WaitStep) []Refusal {
	var found reasons
	waitReasons(tasks, indexedNeeds(tasks), steps, &found)
	return found.refusals()
}

// ComposedPlan is one selected plan in the issue tree.
type ComposedPlan struct {
	Issue string
	Tasks []Task
	Steps func(Task) []WaitStep
}

// CompositionWaitRefusals judges the execution waits of selected plans together, after
// each plan's ordinary needs have passed validation. The subject is the issue giving a plan.
// A refusal names the subject's first task in ID order on its cycle, or no task if none is on it.
// The workflow reports missing qualified endpoints separately.
func CompositionWaitRefusals(subject string, plans []ComposedPlan) []Refusal {
	tasks, needs, input := resolveCompositionWaits(plans)
	if len(tasks) < 2 {
		return nil
	}
	g := newWaitGraph(tasks, needs, input)
	g.subject = subject
	var found reasons
	g.reasons(&found)
	return found.refusals()
}

func resolveCompositionWaits(plans []ComposedPlan) ([]Task, [][]int, []waitInputTask) {
	size := 0
	for _, p := range plans {
		size += len(p.Tasks)
	}
	// The wait wire uses a single string as task identity, so qualify IDs before graph assembly.
	type taskKey struct{ issue, id string }
	index := make(map[taskKey]int, size)
	tasks := make([]Task, 0, size)
	for _, p := range plans {
		prefix := p.Issue + "/"
		for _, task := range p.Tasks {
			index[taskKey{p.Issue, task.ID}] = len(tasks)
			resolved := Task{ID: prefix + task.ID}
			if task.PartOf != "" {
				resolved.PartOf = prefix + task.PartOf
			}
			tasks = append(tasks, resolved)
		}
	}
	needs, local := make([][]int, size), make([][]int, size)
	input := make([]waitInputTask, size)
	at := 0
	for _, p := range plans {
		resolveWaitSteps(p.Tasks, p.Steps, input[at:at+len(p.Tasks)])
		for _, task := range p.Tasks {
			row := make([]int, 0, len(task.Needs)+len(task.Qualified))
			for _, id := range task.Needs {
				if target, ok := index[taskKey{p.Issue, id}]; ok {
					row = append(row, target)
				}
			}
			local[at] = row
			for _, need := range task.Qualified {
				if target, ok := index[taskKey{need.Issue, need.Task}]; ok {
					row = append(row, target)
				}
			}
			needs[at] = row
			at++
		}
	}
	resolveWaitTargets(input, local)
	return tasks, needs, input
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
	subject    string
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

// waitInputTask holds the selected step groups and attestation targets for one task.
// Both the Go graph and the Lean wire consume these already-resolved targets.
type waitInputTask struct {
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
	resolveWaitSteps(tasks, stepsOf, input)
	resolveWaitTargets(input, needs)
	return input
}

func resolveWaitSteps(tasks []Task, stepsOf func(Task) []WaitStep, input []waitInputTask) {
	// An inbound need from another issue must not change whether this task merges.
	needed := neededIDs(tasks)
	for i, task := range tasks {
		in := &input[i]
		in.line, in.lastImplementation = stepsOf(task), -1
		for p, step := range in.line {
			if step.Type == TypeImplementation {
				in.lastImplementation = p
			}
		}
		in.merges = TaskMerges(task, needed[task.ID], in.lastImplementation >= 0)
	}
}

func resolveWaitTargets(input []waitInputTask, localNeeds [][]int) {
	// A task attests work from its own plan, even when its start waits on more tasks.
	seen := make([]int, len(input))
	var queue []int
	for i := range input {
		in := &input[i]
		if slices.ContainsFunc(in.line, WaitStep.Attests) {
			if in.lastImplementation < 0 {
				in.targets, queue = waitImplementationInputs(i, input, localNeeds, seen, queue)
			} else {
				in.targets = []int{i}
			}
		}
	}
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
	g.reasons(found)
}

func (g *waitGraph) reasons(found *reasons) {
	component, count := components(g.edges)
	first, members := make([]int, count), make([]int, count)
	for at, event := range g.events {
		c := component[at]
		if members[c] == 0 || g.before(event, g.events[first[c]]) {
			first[c] = at
		}
		members[c]++
	}
	g.attesterReasons(component, members, first, found)
	parent := make([]int, len(g.events))
	for i := range parent {
		parent[i] = -1
	}
	for c, root := range first {
		if members[c] > 1 {
			found.add(waitsCycle, g.refusalTask(g.events[root].task), func() string {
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
		if g.subject != "" {
			aIssue, _ := g.taskIdentity(a.task)
			bIssue, _ := g.taskIdentity(b.task)
			if aOnSubject, bOnSubject := aIssue == g.subject, bIssue == g.subject; aOnSubject != bOnSubject {
				return aOnSubject
			}
		}
		return g.tasks[a.task].ID < g.tasks[b.task].ID
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	return a.step < b.step
}

func (g *waitGraph) attesterReasons(component, members, first []int, found *reasons) {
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
			task := event.task
			if g.subject != "" {
				task = g.events[first[component[w.merge]]].task
			}
			found.add(waitsAttester, g.refusalTask(task), func() string {
				name, input := g.taskWords(event.task), g.taskWords(target)
				return fmt.Sprintf("step %d of %s attests %s, which merges by itself, and %s needs %s, which starts only once the merge of %s is on main: that merge waits for step %d of %s, and that step waits for the merge.",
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
			path = append(path, g.taskWords(at))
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

func (g *waitGraph) taskIdentity(task int) (issue, id string) {
	if issue, id, qualified := strings.Cut(g.tasks[task].ID, "/"); qualified {
		return issue, id
	}
	return "", g.tasks[task].ID
}

func (g *waitGraph) refusalTask(task int) string {
	issue, id := g.taskIdentity(task)
	if issue != g.subject {
		return ""
	}
	return id
}

// taskWords names a task of a composition by its issue too, the subject's among them, so a cycle
// across plans names each endpoint by its qualified identity (R29); a single plan's task, which
// holds no issue, keeps its bare id.
func (g *waitGraph) taskWords(task int) string {
	issue, id := g.taskIdentity(task)
	if issue != "" {
		return "task " + id + " of " + issue
	}
	return "task " + id
}

func (g *waitGraph) eventWords(event waitEvent) string {
	task := g.taskWords(event.task)
	switch event.kind {
	case waitStart:
		return "the start of " + task
	case waitReport:
		return fmt.Sprintf("the report of step %d of %s", event.step, task)
	case waitLast:
		return "the pass of the last step of " + task
	case waitFinish:
		return "the finish of " + task
	default:
		return "the merge of " + task
	}
}
