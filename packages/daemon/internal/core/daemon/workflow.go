package daemon

import (
	"cmp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
)

type WorkflowState struct {
	Table  Table
	Issues []workflow.State
}

type Part string

const (
	PartWorkflow Part = "workflow"
	PartTable    Part = "table"
)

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

type WorkflowEffect struct {
	Part     Part
	Issue    string
	Workflow workflow.Effect
	Table    TableEffect
}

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
