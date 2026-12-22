package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core/workflow/attesttarget"
)

type partWaitEvent struct {
	kind        waitKind
	task, place int
}

func (e partWaitEvent) words(tasks []Task, lines [][]WaitStep) string {
	task := tasks[e.task]
	switch e.kind {
	case waitStart:
		return "task " + task.ID + " start"
	case waitReport:
		return fmt.Sprintf("task %s step %d (%s) report", task.ID, e.place+1, quoted(lines[e.task][e.place].String()))
	case waitLast:
		return "task " + task.ID + " last-step pass"
	case waitFinish:
		return "task " + task.ID + " finish"
	case waitMerge:
		return "task " + task.ID + " merge"
	default:
		panic("plan: internal wait vertex has no words")
	}
}

type partWaitGraph struct {
	events []partWaitEvent
	edges  [][]int
	lines  [][]WaitStep
}

func (g *partWaitGraph) vertex(kind waitKind, task, place int) int {
	at := len(g.events)
	g.events = append(g.events, partWaitEvent{kind: kind, task: task, place: place})
	g.edges = append(g.edges, nil)
	return at
}

func (g *partWaitGraph) waits(event, on int) {
	g.edges[event] = append(g.edges[event], on)
}

type partTaskWaits struct {
	start, pass, finish, done int
	attestingReports          []int
	reportsTo                 int
	workReports, buildReports int
}

func newPartWaitGraph(tasks []Task, stepsOf func(Task) []WaitStep, partsOnly bool) partWaitGraph {
	g := partWaitGraph{lines: make([][]WaitStep, len(tasks))}
	at := make(map[string]int, len(tasks))
	line := make([]partTaskWaits, len(tasks))
	implements := make([]bool, len(tasks))
	parents := parentsWithParts(tasks)
	var needed map[string]bool
	if !partsOnly {
		needed = neededIDs(tasks)
	}
	for i, task := range tasks {
		at[task.ID] = i
		w := &line[i]
		w.start = g.vertex(waitStart, i, 0)
		w.pass = g.vertex(waitLast, i, 0)
		w.finish = g.vertex(waitFinish, i, 0)
		w.done = w.finish
		steps := stepsOf(task)
		g.lines[i] = steps
		last := len(steps) - 1
		for last >= 0 && steps[last].Type != TypeImplementation {
			last--
		}
		implements[i] = last >= 0 || len(steps) == 0 && implementsWithDefaults(task, last)
		hasWork := implements[i] || len(task.Needs) != 0 || task.IssueRef != "" ||
			parents[task.ID] && task.SubOwnerRole() != ""
		if hasWork && mergesByItself(task, needed, partsOnly) {
			w.done = g.vertex(waitMerge, i, 0)
			g.waits(w.done, w.finish)
		}
		g.waits(w.finish, w.pass)

		g.stepWaits(steps, i, w, last)

		// Work includes this task's needs and parts. A part inherits what its parent
		// builds on, not the parent's work or the work of its siblings.
		w.reportsTo = g.vertex(waitGroup, i, 0)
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
	return g
}

func (g *partWaitGraph) stepWaits(steps []WaitStep, i int, w *partTaskWaits, last int) {
	before := w.start
	for first := 0; first < len(steps); {
		end := first + 1
		for end < len(steps) && steps[end].Together {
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
			if place > last && steps[place].Attests() {
				w.attestingReports = append(w.attestingReports, report)
			}
		}
		before, first = group, end
	}
	g.waits(w.pass, before)
}

func (g *partWaitGraph) needAndAttestationWaits(tasks []Task, at map[string]int, line []partTaskWaits, implements []bool) {
	attestsAt := make([]int, len(tasks))
	for i, w := range line {
		task := tasks[i]
		for _, report := range w.attestingReports {
			g.waits(w.reportsTo, report)
		}
		if implements[i] {
			g.waits(w.finish, w.reportsTo)
			g.waits(w.workReports, w.reportsTo)
		}
		if !implements[i] && len(w.attestingReports) != 0 {
			targets := attesttarget.Direct(task.ID, false, task.Attests, task.Needs, func(id string) bool {
				j, ok := at[id]
				return ok && implements[j]
			})
			for _, id := range targets {
				j := at[id]
				attestsAt[j] = i + 1
				target := line[j]
				g.waits(target.reportsTo, w.reportsTo)
				g.waits(w.finish, target.done)
			}
		}
		for _, id := range task.Needs {
			j, ok := at[id]
			if !ok {
				continue
			}
			need := line[j]
			until := need.pass
			if need.done != need.finish && attestsAt[j] != i+1 {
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

func partWaitReasons(tasks []Task, stepsOf func(Task) []WaitStep, partsOnly bool, found *reasons) {
	g := newPartWaitGraph(tasks, stepsOf, partsOnly)
	component, count := components(g.edges)
	members := make([]int, count)
	for _, c := range component {
		members[c]++
	}
	named := make([]bool, count)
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

func (g partWaitGraph) cycleReason(tasks []Task, path []int) string {
	path = slices.DeleteFunc(path, func(node int) bool { return g.events[node].kind == waitGroup })
	link := func(i int) string {
		return g.events[path[i]].words(tasks, g.lines) + " waits for " + g.events[path[(i+1)%len(path)]].words(tasks, g.lines)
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
