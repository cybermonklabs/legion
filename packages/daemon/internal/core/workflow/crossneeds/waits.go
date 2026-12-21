package crossneeds

import "slices"

func event(kind EventKind, task TaskRef) Event { return Event{Kind: kind, Task: task} }

func reportEvent(task TaskRef, id string) Event {
	return Event{Kind: EventReport, Task: task, Report: id}
}

// WaitGraph derives containment and report waits from the selected parts and report declarations.
func WaitGraph(tasks Composition) []Wait {
	return indexPlan(orderedTasks(tasks)).waitGraph()
}

type attesterIndex struct {
	byTarget map[TaskRef][]int
	reports  []Event
	hits     []int
	seen     []int
}

func indexAttesters(tasks Composition) attesterIndex {
	var index attesterIndex
	for _, row := range tasks {
		for _, group := range row.Groups {
			for _, report := range group {
				if len(report.Attests) == 0 {
					continue
				}
				if index.byTarget == nil {
					index.byTarget = make(map[TaskRef][]int)
				}
				id := len(index.reports)
				index.reports = append(index.reports, reportEvent(row.Selected.Task, report.ID))
				for _, ref := range report.Attests {
					ids := index.byTarget[ref]
					if len(ids) == 0 || ids[len(ids)-1] != id {
						index.byTarget[ref] = append(ids, id)
					}
				}
			}
		}
	}
	if len(index.reports) != 0 {
		index.seen = make([]int, len(index.reports))
	}
	return index
}

func (i *attesterIndex) reportWaits(waits []Wait, finish Event, work []TaskRef, epoch int) []Wait {
	i.hits = i.hits[:0]
	add := func(ref TaskRef) {
		for _, id := range i.byTarget[ref] {
			if i.seen[id] != epoch {
				i.seen[id] = epoch
				i.hits = append(i.hits, id)
			}
		}
	}
	add(finish.Task)
	for _, ref := range work {
		add(ref)
	}
	slices.Sort(i.hits)
	for _, id := range i.hits {
		waits = append(waits, Wait{finish, i.reports[id]})
	}
	return waits
}

func (p planIndex) waitGraph() []Wait {
	var waits []Wait
	attesters := indexAttesters(p.rows)
	for i, row := range p.rows {
		ref := row.Selected.Task
		task := row.ToTask()
		start := event(EventStart, ref)
		for _, parent := range p.parents[ref] {
			waits = append(waits, Wait{start, event(EventStart, parent)})
		}
		for _, need := range task.Needs {
			source := p.byRef[need.Task]
			own := source != nil && p.mergesByItself(*source)
			kind := EventLastPass
			if requiredMilestone(own, own && slices.Contains(task.Attests, need.Task)) == OwnMain {
				kind = EventOwnMerge
			}
			waits = append(waits, Wait{start, event(kind, need.Task)})
		}
		for g, group := range row.Groups {
			for _, report := range group {
				from := reportEvent(ref, report.ID)
				if g == 0 {
					waits = append(waits, Wait{from, start})
					continue
				}
				for _, earlier := range row.Groups[g-1] {
					waits = append(waits, Wait{from, reportEvent(ref, earlier.ID)})
				}
			}
		}
		last := event(EventLastPass, ref)
		if row.Parts != nil {
			waits = append(waits, Wait{last, start})
			for _, part := range row.parts() {
				waits = append(waits, Wait{last, event(EventDone, part)})
			}
		} else if len(row.Groups) > 0 {
			for _, report := range row.Groups[len(row.Groups)-1] {
				waits = append(waits, Wait{last, reportEvent(ref, report.ID)})
			}
		}
		finish := event(EventFinish, ref)
		waits = append(waits, Wait{finish, last})
		if len(attesters.reports) != 0 {
			waits = attesters.reportWaits(waits, finish, p.buildsOn(ref), i+1)
		}
		for _, target := range task.Attests {
			if target != ref {
				waits = append(waits, Wait{finish, event(EventDone, target)})
			}
		}
		done := event(EventDone, ref)
		if p.mergesByItself(row) {
			merge := event(EventOwnMerge, ref)
			waits = append(waits, Wait{merge, finish})
			for _, need := range task.Needs {
				waits = append(waits, Wait{merge, event(EventDone, need.Task)})
			}
			waits = append(waits, Wait{done, merge})
		} else {
			waits = append(waits, Wait{done, finish})
		}
	}
	return waits
}

type vertex struct {
	event    Event
	incoming int
	out      int
}

type arc struct{ to, next int }

// checkWaits peels vertices with no incoming waits. The remaining set is independent of
// peel order. On that set, the first observed vertex and earliest predecessor at each
// step give the same closed walk as the Lean scanner, without rescanning the graph.
func checkWaits(waits []Wait) Validation {
	if len(waits) == 0 {
		return Validation{Kind: Accepted}
	}
	const none = -1
	var vertices []vertex
	ids := make(map[Event]int, len(waits))
	idOf := func(e Event) int {
		if id, ok := ids[e]; ok {
			return id
		}
		id := len(vertices)
		ids[e] = id
		vertices = append(vertices, vertex{event: e, out: none})
		return id
	}
	arcs := make([]arc, len(waits))
	for i, wait := range waits {
		from, to := idOf(wait.From), idOf(wait.To)
		arcs[i] = arc{to, vertices[from].out}
		vertices[from].out = i
		vertices[to].incoming++
	}
	ready := make([]int, 0, len(vertices))
	for id, v := range vertices {
		if v.incoming == 0 {
			ready = append(ready, id)
		}
	}
	for first := 0; first < len(ready); first++ {
		for i := vertices[ready[first]].out; i != none; i = arcs[i].next {
			to := arcs[i].to
			vertices[to].incoming--
			if vertices[to].incoming == 0 {
				ready = append(ready, to)
			}
		}
	}
	if len(ready) == len(vertices) {
		return Validation{Kind: Accepted}
	}
	predecessor := make([]int, len(vertices))
	for i := range predecessor {
		predecessor[i] = none
	}
	first := none
	for id, v := range vertices {
		if v.incoming == 0 {
			continue
		}
		if first == none {
			first = id
		}
		for i := v.out; i != none; i = arcs[i].next {
			to := arcs[i].to
			if vertices[to].incoming != 0 && predecessor[to] == none {
				predecessor[to] = id
			}
		}
	}
	seen := make([]int, len(vertices))
	var backward []int
	current := first
	for seen[current] == 0 {
		backward = append(backward, current)
		seen[current] = len(backward)
		current = predecessor[current]
	}
	start := seen[current] - 1
	tail := make([]Event, len(backward)-start)
	for i := range len(tail) - 1 {
		tail[i] = vertices[backward[len(backward)-1-i]].event
	}
	root := vertices[current].event
	tail[len(tail)-1] = root
	return Validation{Kind: Cycle, Root: root, Tail: tail}
}
