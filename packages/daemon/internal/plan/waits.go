package plan

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// eventKind is what a node of the waits of a plan is (waitsOf): one of the five events that the
// part "Waits in a circle" of the root's Design names, or a node that names no event and stands for
// a set of reports some waits hold, so the graph holds each such wait once and not once for each
// report of the set.
type eventKind int

// The kinds, events first, in the order a cycle's first event is chosen by (waitCycles).
const (
	startEvent  eventKind = iota // the start of a task
	reportEvent                  // the report of a step
	passEvent                    // the pass of a task's last step
	finishEvent                  // the finish of a task
	mergeEvent                   // the merge of a task that merges by itself
	// attestedByNode is the report of each step that attests a task.
	attestedByNode
	// attestsOfNode is the report of each step of a task that attests.
	attestsOfNode
	// attestedFromNode is the report of each step that attests a task, or a task that it needs or
	// holds as a part, at any depth.
	attestedFromNode
	// buildsOnNode is the report of each step that attests a task that a task builds on (R24 of
	// the root): each task it needs and each task that a task holding it as a part, at any level,
	// needs, and each task that one of these needs or holds as a part, and so on.
	buildsOnNode
)

// event is one node of the waits of a plan: its kind, the task it is of, by its place in the plan's
// tasks, and for a report the place of its step, from 1, or 0 for the report of the project's
// default steps of a task that runs them where the caller holds none (unheldDefaults), which the
// waits read as one step.
type event struct {
	kind       eventKind
	task, step int
}

// waitGraph is the waits of a plan: its nodes, and for each node the nodes it waits for.
type waitGraph struct {
	events []event
	waits  [][]int
}

// taskNodes is where the nodes of one task stand among a waitGraph's: its start, the report of its
// first step and its count of reports, the pass of its last step, its finish, and its merge, -1
// for a task that does not merge by itself; then the nodes of its sets of reports (eventKind),
// each -1 where the graph holds none of the waits that R24 of the root brings.
type taskNodes struct {
	start, report, reports, pass, finish, merge   int
	attestedBy, attestsOf, attestedFrom, buildsOn int
}

// reportsOf is the count of reports of task i of x: one for each step it runs (runOf), one for the
// project's default steps where it runs them and the caller holds none (unheldDefaults), and none
// for the task of a sub-owner, whose work is its parts.
func (x *attestations) reportsOf(i int) int {
	if x.unheldDefaults(i) {
		return 1
	}
	return len(x.runs[i])
}

// waitsOf is the waits of x, as the part "Waits in a circle" of the root's Design lists them, a
// task done at its merge where it merges by itself and at its finish otherwise. Each step is a
// group of its own, since no step of this release runs together with another.
//
//   - The report of a step waits for the start of its task where the step is its first, and else
//     for the report of the step before it.
//   - The start of a task waits for the start of the task it is a part of, and for each task it
//     needs, for its merge where that task merges by itself and this task does not attest it, and
//     else for the pass of its last step.
//   - The pass of a task's last step waits for the report of that step; for a task with a
//     sub-owner, for the start of the task and for each of its parts to be done.
//   - The finish of a task waits for the pass of its last step, for the report of each step that
//     attests it, for the report of each step that attests a task it builds on, and for each
//     other task that its steps attest to be done.
//   - The merge of a task waits for its finish and for each task it needs to be done.
//
// The third group of an experiment is outside the waits R24 brings (alone): there a start waits
// for the merge of each task it needs that merges by itself, and a finish for the pass of its last
// step alone. A need within a set of tasks that need each other is left out of every wait, since
// Validate names that set already (cycles). The waits for sets of reports go through one node of
// each set (eventKind), so the graph holds a node for each event and for each set, and a wait for
// each step, each need, each part and each task a step attests: it is linear in those, where a wait
// of each finish for each report of the tasks it builds on would be quadratic in a chain of tasks.
func waitsOf(x *attestations, alone bool) waitGraph {
	var g waitGraph
	node := func(kind eventKind, task, step int) int {
		g.events = append(g.events, event{kind: kind, task: task, step: step})
		return len(g.events) - 1
	}
	parent := make([]int, len(x.tasks))
	parts := make([][]int, len(x.tasks))
	for i, task := range x.tasks {
		parent[i] = -1
		if at, ok := x.needing.at[task.PartOf]; ok && task.PartOf != "" {
			parent[i] = at
			parts[at] = append(parts[at], i)
		}
	}
	nodes := make([]taskNodes, len(x.tasks))
	for i := range x.tasks {
		n := taskNodes{merge: -1, attestedBy: -1, attestsOf: -1, attestedFrom: -1, buildsOn: -1}
		n.start = node(startEvent, i, 0)
		n.report, n.reports = len(g.events), x.reportsOf(i)
		for k := range n.reports {
			step := k + 1
			if x.unheldDefaults(i) {
				step = 0
			}
			node(reportEvent, i, step)
		}
		n.pass = node(passEvent, i, 0)
		n.finish = node(finishEvent, i, 0)
		if x.merges[i] {
			n.merge = node(mergeEvent, i, 0)
		}
		if !alone {
			n.attestedBy = node(attestedByNode, i, 0)
			n.attestsOf = node(attestsOfNode, i, 0)
			n.attestedFrom = node(attestedFromNode, i, 0)
			n.buildsOn = node(buildsOnNode, i, 0)
		}
		nodes[i] = n
	}
	g.waits = make([][]int, len(g.events))
	wait := func(from, to int) { g.waits[from] = append(g.waits[from], to) }
	done := func(i int) int {
		if nodes[i].merge >= 0 {
			return nodes[i].merge
		}
		return nodes[i].finish
	}
	needs := needsOutsideCycles(x.needs)
	for i, task := range x.tasks {
		n := nodes[i]
		for k := range n.reports {
			if k == 0 {
				wait(n.report, n.start)
			} else {
				wait(n.report+k, n.report+k-1)
			}
		}
		if parent[i] >= 0 {
			wait(n.start, nodes[parent[i]].start)
		}
		for _, need := range needs[i] {
			if x.merges[need] && (alone || !x.attests(i, need)) {
				wait(n.start, nodes[need].merge)
			} else {
				wait(n.start, nodes[need].pass)
			}
		}
		if n.reports > 0 {
			wait(n.pass, n.report+n.reports-1)
		}
		if task.Owner != "" {
			wait(n.pass, n.start)
			for _, part := range parts[i] {
				wait(n.pass, done(part))
			}
		}
		wait(n.finish, n.pass)
		if n.merge >= 0 {
			wait(n.merge, n.finish)
			for _, need := range needs[i] {
				wait(n.merge, done(need))
			}
		}
		if alone {
			continue
		}
		wait(n.finish, n.attestedBy)
		wait(n.finish, n.buildsOn)
		for _, u := range x.attested[i] {
			if u != i {
				wait(n.finish, done(u))
			}
			wait(nodes[u].attestedBy, n.attestsOf)
		}
		for _, place := range x.attesting[i] {
			wait(n.attestsOf, n.report+max(place-1, 0))
		}
		wait(n.attestedFrom, n.attestedBy)
		for _, need := range needs[i] {
			wait(n.attestedFrom, nodes[need].attestedFrom)
			wait(n.buildsOn, nodes[need].attestedFrom)
		}
		for _, part := range parts[i] {
			wait(n.attestedFrom, nodes[part].attestedFrom)
		}
		if parent[i] >= 0 {
			wait(n.buildsOn, nodes[parent[i]].buildsOn)
		}
	}
	return g
}

// needsOutsideCycles is needs, each task's needs by place, without each need of a task of its own
// set of tasks that need each other (components), a need of itself among them: Validate refuses
// each such set with a reason of its own (cycles), so the waits name no cycle through them again.
func needsOutsideCycles(needs [][]int) [][]int {
	component, _ := components(needs)
	kept := make([][]int, len(needs))
	for i, of := range needs {
		for _, need := range of {
			if component[need] != component[i] {
				kept[i] = append(kept[i], need)
			}
		}
	}
	return kept
}

// waitCycles is one cycle of the waits of x (waitsOf) for each set of events that wait for each
// other through them: each strongly connected component of the graph that holds an event and a
// cycle (components). Its cycle is the shortest one (cycleFrom) from its first event, the event of
// the first task in id order and, of that task's, the first by its kind and then its step; and it
// names its events alone, each waiting for the next and the last for the first, the nodes of sets
// of reports left out. The cycles are in the order of their first events. One pass finds the sets,
// and one search of each set names its cycle, so it takes time linear in the graph, as cycles does
// in the needs.
func waitCycles(x *attestations, alone bool) [][]event {
	g := waitsOf(x, alone)
	component, count := components(g.waits)
	first := make([]int, count)
	members := make([]int, count)
	itself := make([]bool, count)
	for c := range first {
		first[c] = -1
	}
	order := func(a, b int) int {
		ea, eb := g.events[a], g.events[b]
		return cmp.Or(strings.Compare(x.tasks[ea.task].ID, x.tasks[eb.task].ID), cmp.Compare(ea.task, eb.task),
			cmp.Compare(ea.kind, eb.kind), cmp.Compare(ea.step, eb.step))
	}
	for at, e := range g.events {
		c := component[at]
		members[c]++
		itself[c] = itself[c] || slices.Contains(g.waits[at], at)
		if e.kind <= mergeEvent && (first[c] < 0 || order(at, first[c]) < 0) {
			first[c] = at
		}
	}
	var starts []int
	for c := range count {
		if first[c] >= 0 && (members[c] > 1 || itself[c]) {
			starts = append(starts, first[c])
		}
	}
	slices.SortFunc(starts, order)
	parent := make([]int, len(g.events))
	for i := range parent {
		parent[i] = -1
	}
	found := make([][]event, 0, len(starts))
	for _, start := range starts {
		var chain []event
		for _, at := range cycleFrom(g.waits, component, parent, start) {
			if e := g.events[at]; e.kind <= mergeEvent {
				chain = append(chain, e)
			}
		}
		found = append(found, chain)
	}
	return found
}

// waitCycleReasons adds to found one reason for each set of events of x that wait for each other
// (waitCycles), of the waits without those R24 brings where alone: it names the task of the
// cycle's first event and the cycle's chain of events (waitChain). No event of such a set can
// happen, so Legion cannot carry the plan out (R14 of the root).
func waitCycleReasons(x *attestations, alone bool, found *reasons) {
	for _, chain := range waitCycles(x, alone) {
		task := x.tasks[chain[0].task].ID
		found.add(waitCycle, task, func() string {
			return fmt.Sprintf("the waits of task %s form a cycle, so none of them ends: %s.", task, x.waitChain(chain))
		})
	}
}

// eventWord is e as a reason names it.
func (x *attestations) eventWord(e event) string {
	id := x.tasks[e.task].ID
	switch e.kind {
	case startEvent:
		return "the start of task " + id
	case reportEvent:
		if e.step == 0 {
			return "the report of the default steps of task " + id
		}
		return "the report of step " + strconv.Itoa(e.step) + " of task " + id
	case passEvent:
		return "the pass of the last step of task " + id
	case finishEvent:
		return "the finish of task " + id
	}
	return "the merge of task " + id
}

// waitChain is a cycle's chain of events as its reason names it, each event waiting for the next
// and the last for the first: every wait of a cycle of at most MostReasons events, and of a longer
// one its first MostReasons - 1 waits, a count of the waits between, and the wait that closes it,
// as chainOf names a cycle of needs. So a chain names at most MostReasons + 1 events, each of one
// task id.
func (x *attestations) waitChain(chain []event) string {
	var b strings.Builder
	b.WriteString(x.eventWord(chain[0]))
	link := " waits for "
	for _, e := range chain[1:min(len(chain), MostReasons)] {
		b.WriteString(link + x.eventWord(e))
		link = ", which waits for "
	}
	if left := len(chain) - MostReasons; left > 0 {
		word := " more waits for "
		if left == 1 {
			word = " more wait for "
		}
		b.WriteString(", which waits through " + strconv.Itoa(left) + word + x.eventWord(chain[len(chain)-1]))
	}
	b.WriteString(link + x.eventWord(chain[0]))
	return b.String()
}
