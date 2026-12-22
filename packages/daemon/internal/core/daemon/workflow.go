package daemon

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// WorkflowState is the composed step's state with the workflow core in it: the obligation table, and
// the state of each issue the runner loaded, sorted by Issue.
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

// StepWorkflowWorkerFailure gives one supervised worker failure to its owning workflow,
// carrying the outcome and any obligation changes through the same table as a report.
func StepWorkflowWorkerFailure(l Limits, s WorkflowState, issue string, at core.Time, failure workflow.WorkerFailure) (WorkflowState, []WorkflowEffect) {
	st := &workflowRouting{l: l, s: s}
	if i, found := st.issueIndex(issue); found {
		next, effects := workflow.StepWorkerFailure(st.s.Issues[i], at, failure)
		st.takeCore(i, issue, at, next, effects)
	}
	return st.s, st.effects
}

// workflowRouting holds one workflow step under way.
type workflowRouting struct {
	l       Limits
	s       WorkflowState
	effects []WorkflowEffect
}

func (st *workflowRouting) core(issue string, e workflow.Event) {
	i, found := st.issueIndex(issue)
	if !found {
		return
	}
	next, effects := workflow.Step(st.s.Issues[i], e)
	st.takeCore(i, issue, e.At, next, effects)
}

func (st *workflowRouting) issueIndex(issue string) (int, bool) {
	return slices.BinarySearchFunc(st.s.Issues, issue, func(s workflow.State, issue string) int {
		return cmp.Compare(s.Issue, issue)
	})
}

func (st *workflowRouting) takeCore(i int, issue string, at core.Time, next workflow.State, effects []workflow.Effect) {
	issues := slices.Clone(st.s.Issues)
	issues[i] = next
	st.s.Issues = issues
	for _, f := range effects {
		st.coreEffect(issue, at, f)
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
