package crossneeds

import (
	"cmp"
	"slices"
)

type ReportRef struct {
	Task   TaskRef
	Report string
}

type Report struct {
	ID      string
	Attests []TaskRef
}

// PlanTask is selected executable work. A non-nil Parts names a sub-owner task, including
// one with no selected parts yet. Other tasks give their reports in consecutive groups.
type PlanTask struct {
	Selected      SelectedRef
	Repository    string
	Needs         []SelectedRef
	Availability  Availability
	Groups        [][]Report
	Parts         *[]TaskRef
	ExplicitMerge bool
}

type Composition []PlanTask

func (row PlanTask) ToTask() Task {
	task := Task{Selected: row.Selected, Repository: row.Repository, Needs: row.Needs}
	var seen map[TaskRef]struct{}
	for _, group := range row.Groups {
		for _, report := range group {
			for _, ref := range report.Attests {
				if _, ok := seen[ref]; ok {
					continue
				}
				if seen == nil {
					seen = make(map[TaskRef]struct{})
				}
				seen[ref] = struct{}{}
				task.Attests = append(task.Attests, ref)
			}
		}
	}
	return task
}

func (row PlanTask) parts() []TaskRef {
	if row.Parts == nil {
		return nil
	}
	return *row.Parts
}

func compareRef(a, b TaskRef) int {
	return cmp.Or(cmp.Compare(a.OriginIssue, b.OriginIssue), cmp.Compare(a.OriginalBlock, b.OriginalBlock))
}

type planIndex struct {
	rows    Composition
	byRef   map[TaskRef]*PlanTask
	parents map[TaskRef][]TaskRef
	needed  map[TaskRef]struct{}
}

func orderedTasks(tasks Composition) Composition {
	rows := slices.Clone(tasks)
	slices.SortStableFunc(rows, func(a, b PlanTask) int { return compareRef(a.Selected.Task, b.Selected.Task) })
	return rows
}

func indexPlan(rows Composition) planIndex {
	p := planIndex{rows: rows, byRef: make(map[TaskRef]*PlanTask, len(rows))}
	var lastParent map[TaskRef]int
	for i := range rows {
		row := &rows[i]
		ref := row.Selected.Task
		if p.byRef[ref] == nil {
			p.byRef[ref] = row
		}
		for _, part := range row.parts() {
			if lastParent[part] == i+1 {
				continue
			}
			if p.parents == nil {
				p.parents = make(map[TaskRef][]TaskRef)
				lastParent = make(map[TaskRef]int)
			}
			lastParent[part] = i + 1
			p.parents[part] = append(p.parents[part], ref)
		}
		for _, need := range row.Needs {
			if need.Task == ref {
				continue
			}
			if p.needed == nil {
				p.needed = make(map[TaskRef]struct{})
			}
			p.needed[need.Task] = struct{}{}
		}
	}
	return p
}

func (p planIndex) mergesByItself(row PlanTask) bool {
	ref := row.Selected.Task
	_, needed := p.needed[ref]
	return row.ExplicitMerge || (len(p.parents[ref]) == 0 && !needed)
}

// MergesByItself includes qualified inbound needs when determining the default merge.
func MergesByItself(tasks Composition, row PlanTask) bool {
	if row.ExplicitMerge {
		return true
	}
	ref := row.Selected.Task
	for _, other := range tasks {
		if slices.Contains(other.parts(), ref) || (other.Selected.Task != ref &&
			slices.ContainsFunc(other.Needs, func(n SelectedRef) bool { return n.Task == ref })) {
			return false
		}
	}
	return true
}

func (p planIndex) readable(ref TaskRef) *PlanTask {
	row := p.byRef[ref]
	if row == nil || row.Availability != Active {
		return nil
	}
	return row
}

func (p planIndex) buildsOn(ref TaskRef) []TaskRef {
	if row := p.byRef[ref]; row != nil && len(row.Needs) == 0 && len(p.parents[ref]) == 0 {
		return nil
	}
	ancestors := closure(len(p.rows), []TaskRef{ref}, func(visit func(TaskRef), ref TaskRef) {
		for _, parent := range p.parents[ref] {
			visit(parent)
		}
	})
	var inherited []TaskRef
	for _, ancestor := range ancestors {
		if row := p.byRef[ancestor]; row != nil {
			for _, need := range row.Needs {
				inherited = append(inherited, need.Task)
			}
		}
	}
	return closure(len(p.rows), inherited, func(visit func(TaskRef), ref TaskRef) {
		if row := p.byRef[ref]; row != nil {
			for _, need := range row.Needs {
				visit(need.Task)
			}
			for _, part := range row.parts() {
				visit(part)
			}
		}
	})
}

// BuildsOn follows inherited needs, then the needs and selected parts of those inputs.
func BuildsOn(tasks Composition, ref TaskRef) []TaskRef {
	return indexPlan(tasks).buildsOn(ref)
}

// closure preserves the Lean model's ordering: latest frontier first, with each frontier
// in discovery order. The limit bounds the breadth-first walk by the selected composition.
func closure(limit int, first []TaskRef, next func(func(TaskRef), TaskRef)) []TaskRef {
	if limit == 0 || len(first) == 0 {
		return nil
	}
	seen := make(map[TaskRef]struct{})
	var reached []TaskRef
	visit := func(ref TaskRef) {
		if _, ok := seen[ref]; ok {
			return
		}
		seen[ref] = struct{}{}
		reached = append(reached, ref)
	}
	for _, ref := range first {
		visit(ref)
	}
	var widths []int
	start := 0
	for depth := range limit {
		if start == len(reached) {
			break
		}
		end := len(reached)
		widths = append(widths, end-start)
		if depth+1 < limit {
			for _, ref := range reached[start:end] {
				next(visit, ref)
			}
		}
		start = end
	}
	slices.Reverse(reached)
	start = 0
	for i := len(widths) - 1; i >= 0; i-- {
		end := start + widths[i]
		slices.Reverse(reached[start:end])
		start = end
	}
	return reached
}

type EventKind uint8

const (
	EventStart EventKind = iota
	EventReport
	EventLastPass
	EventFinish
	EventOwnMerge
	EventDone
)

type Event struct {
	Kind   EventKind
	Task   TaskRef
	Report string
}

// Wait is directed from the event that waits to the event it requires.
type Wait struct{ From, To Event }

type InvalidKind uint8

const (
	InvalidReference InvalidKind = iota
	InvalidNeed
	InvalidAttestedWork
	DuplicateTask
	InvalidTask
)

type Invalid struct {
	Kind     InvalidKind
	Consumer TaskRef
	Source   TaskRef
	Need     SelectedRef
	Report   ReportRef
	Target   TaskRef
	Task     TaskRef
}

type ValidationKind uint8

const (
	Accepted ValidationKind = iota
	InvalidComposition
	Cycle
)

// Validation refuses either the first invalid selected declaration or a closed walk. Tail starts
// after Root and ends at Root again, so every pair in the walk is a real wait.
type Validation struct {
	Kind    ValidationKind
	Invalid Invalid
	Root    Event
	Tail    []Event
}

func (p planIndex) invalid() (Invalid, bool) {
	for i := 1; i < len(p.rows); i++ {
		if ref := p.rows[i].Selected.Task; p.rows[i-1].Selected.Task == ref {
			return Invalid{Kind: DuplicateTask, Task: ref}, true
		}
	}
	for _, row := range p.rows {
		if reason, refused := p.invalidTask(row); refused {
			return reason, true
		}
	}
	return Invalid{}, false
}

func (p planIndex) invalidTask(row PlanTask) (Invalid, bool) {
	ref := row.Selected.Task
	if (row.Parts == nil) != (len(row.Groups) > 0) || len(p.parents[ref]) > 1 {
		return Invalid{Kind: InvalidTask, Task: ref}, true
	}
	var ids map[string]struct{}
	if len(row.Groups) > 1 || (len(row.Groups) == 1 && len(row.Groups[0]) > 1) {
		ids = make(map[string]struct{})
	}
	for _, group := range row.Groups {
		if len(group) == 0 {
			return Invalid{Kind: InvalidTask, Task: ref}, true
		}
		for _, report := range group {
			if _, duplicate := ids[report.ID]; duplicate {
				return Invalid{Kind: InvalidTask, Task: ref}, true
			}
			if ids != nil {
				ids[report.ID] = struct{}{}
			}
		}
	}
	for _, need := range row.Needs {
		if target := p.readable(need.Task); target == nil || target.Selected != need {
			return Invalid{Kind: InvalidNeed, Consumer: ref, Need: need}, true
		}
	}
	for _, part := range row.parts() {
		if p.readable(part) == nil {
			return Invalid{Kind: InvalidReference, Consumer: ref, Source: part}, true
		}
	}
	for _, group := range row.Groups {
		for _, report := range group {
			for _, target := range report.Attests {
				source := p.readable(target)
				if source == nil || source.Repository != row.Repository || (target != ref &&
					!slices.ContainsFunc(row.Needs, func(n SelectedRef) bool { return n.Task == target })) {
					return Invalid{Kind: InvalidAttestedWork, Report: ReportRef{Task: ref, Report: report.ID}, Target: target}, true
				}
			}
		}
	}
	return Invalid{}, false
}

// Validate reads the whole candidate before checking its implicit event waits.
func Validate(tasks Composition) Validation {
	p := indexPlan(orderedTasks(tasks))
	if reason, refused := p.invalid(); refused {
		return Validation{Kind: InvalidComposition, Invalid: reason}
	}
	return checkWaits(p.waitGraph())
}

type StoredComposition struct {
	Selected Composition
	Starts   []TaskRef
}

// Activate changes only a valid selection. Starting tasks is a separate decision.
func Activate(stored StoredComposition, candidate Composition) StoredComposition {
	if Validate(candidate).Kind == Accepted {
		stored.Selected = candidate
	}
	return stored
}
