package daemon

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// WorkflowState is the composed step's state with the workflow core in it: the obligation table of
// the issue the runner applies to, beside the project's outage row, and the state of each issue the
// runner loaded, sorted by Issue.
type WorkflowState struct {
	Table  Table
	Issues []workflow.State
}

// Part names the part of the composed step an event goes to, or an effect comes from.
type Part string

const (
	PartWorkflow Part = "workflow"
	PartTable    Part = "table"
)

// WorkflowEvent is one input of the composed step: an event of the workflow core for the issue Issue,
// or an event the runner gives the table.
type WorkflowEvent struct {
	Part     Part
	Issue    string
	Workflow workflow.Event
	Table    TableEvent
}

func WorkflowCoreEvent(issue string, e workflow.Event) WorkflowEvent {
	return WorkflowEvent{Part: PartWorkflow, Issue: issue, Workflow: e}
}

func WorkflowTableEvent(e TableEvent) WorkflowEvent {
	return WorkflowEvent{Part: PartTable, Table: e}
}

// WorkflowEffect is one effect of the composed step: an effect the workflow core of the issue Issue
// emitted, or one the table emitted. Each keeps the identity its own part minted.
type WorkflowEffect struct {
	Part     Part
	Issue    string
	Workflow workflow.Effect
	Table    TableEffect
}

// StepWorkflow applies e to s under l.
//
//   - An event of the workflow core goes to workflow.Step of its issue; an issue s does not hold
//     changes nothing. Each Open, Close and Moot the core answers becomes the table's input in the
//     same step, at the event's time and in the order the core emitted them (C5). Every other
//     effect of the core is an effect of the step.
//   - The runner gives the table only point events: an obligation is opened, closed or withdrawn
//     only by its core's effect, and its owner is checked only after its core's step. Every effect
//     of the table is an effect of the step, but AtWorkPoint.
//   - At the work point of a step or held start the workflow core opened, the core of that issue
//     gets workflow.NewWorkPoint first, and its Open, Close and Moot go to the table; then the table
//     gets the owner check, so a wait the core ends at its work point tells no one.
//     The owner check follows every work point, of every kind.
//
// StepWorkflow returns nil for no effects.
func StepWorkflow(l Limits, s WorkflowState, e WorkflowEvent) (WorkflowState, []WorkflowEffect) {
	st := &workflowRouting{l: l, s: s}
	switch e.Part {
	case PartWorkflow:
		st.core(e.Issue, e.Workflow)
	case PartTable:
		st.table(e.Table)
	}
	return st.s, st.effects
}

// NeedsOutage says whether the step of e in s may read or write the project's outage row: e is the
// runner's point event of an outage point, or the issue's table holds an entry in an item, which the
// core's Close or Moot may end. The runner locks the outage row only where it holds.
func NeedsOutage(s WorkflowState, e WorkflowEvent) bool {
	return e.Part == PartTable && e.Table.Kind == TablePoint && e.Table.Point == PointOutage ||
		inItem(s.Table.Entries)
}

// workflowRouting holds one workflow step under way.
type workflowRouting struct {
	l       Limits
	s       WorkflowState
	effects []WorkflowEffect
}

func (st *workflowRouting) core(issue string, e workflow.Event) {
	i, found := slices.BinarySearchFunc(st.s.Issues, issue, func(s workflow.State, issue string) int {
		return cmp.Compare(s.Issue, issue)
	})
	if !found {
		return
	}
	next, effects := workflow.Step(st.s.Issues[i], e)
	issues := slices.Clone(st.s.Issues)
	issues[i] = next
	st.s.Issues = issues
	for _, f := range effects {
		st.coreEffect(issue, e.At, f)
	}
}

func (st *workflowRouting) coreEffect(issue string, at core.Time, f workflow.Effect) {
	switch f.Kind {
	case workflow.EffectOpen:
		st.give(OpenEvent(at, f.Open))
	case workflow.EffectClose:
		st.give(CloseEvent(at, f.Close))
	case workflow.EffectMoot:
		st.give(MootEvent(at, f.Moot))
	default:
		st.effects = append(st.effects, WorkflowEffect{Part: PartWorkflow, Issue: issue, Workflow: f})
	}
}

// give applies e to the table; e is no point event, so the table answers no work point.
func (st *workflowRouting) give(e TableEvent) {
	next, effects := StepTable(st.l, st.s.Table, e)
	st.s.Table = next
	for _, f := range effects {
		st.effects = append(st.effects, WorkflowEffect{Part: PartTable, Table: f})
	}
}

func (st *workflowRouting) table(e TableEvent) {
	if e.Kind != TablePoint {
		return
	}
	next, effects := StepTable(st.l, st.s.Table, e)
	st.s.Table = next
	for _, f := range effects {
		st.tableEffect(e.At, f)
	}
}

func (st *workflowRouting) tableEffect(at core.Time, f TableEffect) {
	if f.Kind == AtWorkPoint {
		st.workPoint(at, f.Ref)
		return
	}
	st.effects = append(st.effects, WorkflowEffect{Part: PartTable, Table: f})
}

func (st *workflowRouting) workPoint(at core.Time, ref ID) {
	if ref.Kind == workflow.ObligationStep || ref.Kind == "start" {
		if issue, _, cut := strings.Cut(ref.Subject, "/"); cut {
			st.core(issue, workflow.NewWorkPoint(at, ref.Kind, ref.Subject, ref.Episode))
		}
	}
	st.give(OwnerCheckEvent(at, ref))
}
