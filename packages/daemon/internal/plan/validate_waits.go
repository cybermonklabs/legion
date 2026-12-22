package plan

import (
	"fmt"
	"slices"
	"strings"
)

type waitKind uint8

const (
	waitGroup waitKind = iota // an internal vertex that shares a set of waits
	waitStart
	waitReport
	waitPass
	waitFinish
	waitMerge
)

type waitEvent struct {
	kind        waitKind
	task, place int
}

func (e waitEvent) words(tasks []Task) string {
	task := tasks[e.task]
	switch e.kind {
	case waitStart:
		return "task " + task.ID + " start"
	case waitReport:
		return fmt.Sprintf("task %s step %d (%s) report", task.ID, e.place+1, quoted(task.Steps[e.place].String()))
	case waitPass:
		return "task " + task.ID + " last-step pass"
	case waitFinish:
		return "task " + task.ID + " finish"
	case waitMerge:
		return "task " + task.ID + " merge"
	default:
		panic("plan: internal wait vertex has no words")
	}
}

type waitGraph struct {
	events []waitEvent
	edges  [][]int
}

func (g *waitGraph) vertex(kind waitKind, task, place int) int {
	at := len(g.events)
	g.events = append(g.events, waitEvent{kind: kind, task: task, place: place})
	g.edges = append(g.edges, nil)
	return at
}

func (g *waitGraph) waits(event, on int) {
	g.edges[event] = append(g.edges[event], on)
}

type taskWaits struct {
	start, pass, finish, done int
	attestingReports          []int
	reportsTo, targetsDone    int
	workReports, buildReports int
}

func newWaitGraph(tasks []Task, roles map[string]RoleDef, partsOnly bool) (waitGraph, map[string]int, []taskWaits) {
	var g waitGraph
	at := make(map[string]int, len(tasks))
	line := make([]taskWaits, len(tasks))
	implements := make([]bool, len(tasks))
	var needed map[string]bool
	if !partsOnly {
		needed = neededIDs(tasks)
	}
	for i, task := range tasks {
		at[task.ID] = i
		w := &line[i]
		w.start = g.vertex(waitStart, i, 0)
		w.pass = g.vertex(waitPass, i, 0)
		w.finish = g.vertex(waitFinish, i, 0)
		w.done = w.finish
		if mergesByItself(task, needed, partsOnly) {
			w.done = g.vertex(waitMerge, i, 0)
			g.waits(w.done, w.finish)
		}
		g.waits(w.finish, w.pass)

		last := lastDeclaredImplementation(task, roles)
		implements[i] = implementsWithDefaults(task, last)
		g.stepWaits(task, i, w, roles, last)

		// Work includes this task's needs and parts. A part inherits what its parent
		// builds on, not the parent's work or the work of its siblings.
		w.reportsTo = g.vertex(waitGroup, i, 0)
		w.targetsDone = g.vertex(waitGroup, i, 0)
		w.workReports = g.vertex(waitGroup, i, 0)
		w.buildReports = g.vertex(waitGroup, i, 0)
		g.waits(w.finish, w.buildReports)
	}
	for i, task := range tasks {
		w := line[i]
		if parent, ok := at[task.PartOf]; task.PartOf != "" && ok {
			p := line[parent]
			g.waits(w.start, p.start)
			if ownerTask := tasks[parent]; !ownerTask.NamesSteps() && ownerTask.SubOwnerRole() != "" {
				g.waits(p.pass, w.done)
			}
			g.waits(w.buildReports, p.buildReports)
			g.waits(p.workReports, w.workReports)
		}
	}
	g.needAndAttestationWaits(tasks, at, line, implements)
	return g, at, line
}

func (g *waitGraph) stepWaits(task Task, i int, w *taskWaits, roles map[string]RoleDef, last int) {
	// The project's default steps attest only their own work, so their pass can wait on
	// their start directly without hiding any wait on another task.
	before := w.start
	for first := 0; first < len(task.Steps); {
		end := first + 1
		for end < len(task.Steps) && task.Steps[end].Together {
			end++
		}
		// One join vertex represents all reports of a group to the group that waits for it.
		group := -1
		if end-first > 1 {
			group = g.vertex(waitGroup, i, 0)
		}
		for place := first; place < end; place++ {
			report := g.vertex(waitReport, i, place)
			g.waits(report, before)
			if group == -1 {
				group = report
			} else {
				g.waits(group, report)
			}
			step := task.Steps[place]
			if place > last && StepAttests(step, roles[step.Role].Type) {
				w.attestingReports = append(w.attestingReports, report)
			}
		}
		before, first = group, end
	}
	g.waits(w.pass, before)
}

func (g *waitGraph) needAndAttestationWaits(tasks []Task, at map[string]int, line []taskWaits, implements []bool) {
	for i, w := range line {
		for _, report := range w.attestingReports {
			g.waits(w.reportsTo, report)
		}
		if implements[i] {
			g.waits(w.finish, w.reportsTo)
			g.waits(w.workReports, w.reportsTo)
			g.waits(w.targetsDone, w.done)
		} else if len(w.attestingReports) != 0 {
			g.waits(w.finish, w.targetsDone)
		}
		for _, id := range tasks[i].Needs {
			j, ok := at[id]
			if !ok {
				continue
			}
			need := line[j]
			// An implementation task's attesters read only its own work, not its dependencies.
			if !implements[i] {
				g.waits(need.reportsTo, w.reportsTo)
				g.waits(w.targetsDone, need.targetsDone)
			}
			attestsNeed := !implements[i] && implements[j] && len(w.attestingReports) != 0
			until := need.pass
			if need.done != need.finish && !attestsNeed {
				until = need.done
			}
			g.waits(w.start, until)
			if w.done != w.finish {
				g.waits(w.done, need.done)
			}
			// A task waits for its needs' attesters without becoming a target of those attestations.
			g.waits(w.buildReports, need.workReports)
			g.waits(w.workReports, need.workReports)
		}
	}
}

func waitCycleReasons(tasks []Task, roles map[string]RoleDef, partsOnly bool, found *reasons) {
	g, at, line := newWaitGraph(tasks, roles, partsOnly)
	component, count := components(g.edges)
	members := make([]int, count)
	for _, c := range component {
		members[c]++
	}
	named := make([]bool, count)
	// A need cycle always connects its start events. Prefer the existing task-only witness
	// in that component, so authors see the same words for a cycle they could already give.
	for _, cycle := range cycles(tasks) {
		first := cycle[0]
		c := component[line[at[first]].start]
		if !named[c] {
			named[c] = true
			found.add(needsItself, first, func() string {
				return fmt.Sprintf("task %s needs itself: %s.", first, chainOf(cycle))
			})
		}
	}
	var parent []int
	// Vertex and edge insertion order comes from the plan's slices, not map iteration,
	// so the same plan gets the same witness when a component has several cycles.
	for node, event := range g.events {
		c := component[node]
		if named[c] || members[c] < 2 || event.kind == waitGroup {
			continue
		}
		named[c] = true
		found.add(waitCycle, tasks[event.task].ID, func() string {
			if parent == nil {
				parent = make([]int, len(g.events))
				for i := range parent {
					parent[i] = -1
				}
			}
			path := cycleFrom(g.edges, component, parent, node)
			return g.cycleReason(tasks, path)
		})
	}
}

func (g waitGraph) cycleReason(tasks []Task, path []int) string {
	path = slices.DeleteFunc(path, func(node int) bool { return g.events[node].kind == waitGroup })
	link := func(i int) string {
		return g.events[path[i]].words(tasks) + " waits for " + g.events[path[(i+1)%len(path)]].words(tasks)
	}
	links := make([]string, 0, min(len(path), MostReasons+1))
	for i := range min(len(path), MostReasons) - 1 {
		links = append(links, link(i))
	}
	if left := len(path) - MostReasons; left > 0 {
		word := "waits"
		if left == 1 {
			word = "wait"
		}
		links = append(links, fmt.Sprintf("%d more %s", left, word))
	}
	return "the plan has a cycle of waits: " + strings.Join(append(links, link(len(path)-1)), ", ") + "."
}
