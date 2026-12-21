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
//     same step, at the event's time and in the order the core emitted them (C5), a Moot of kind
//     round among them; a round effect becomes the Open of its round obligation (roundOpen). At a
//     report, the round obligation of each task whose episode the core's step cleared then closes
//     answered (answerRound). Every other effect of the core is an effect of the step.
//   - The runner gives the table only point events: an obligation is opened, closed or withdrawn
//     only by its core's effect, and its owner is checked only after its core's step. Every effect
//     of the table is an effect of the step, but AtWorkPoint.
//   - At the work point of a step, held start or technical read, the workflow core of its issue
//     gets workflow.NewWorkPoint first. A technical read the workflow keeps open gets another work
//     point, not an owner check; for other kinds the check follows the core's effects.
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
	before := st.s.Issues[i]
	next, effects := workflow.Step(before, e)
	issues := slices.Clone(st.s.Issues)
	issues[i] = next
	st.s.Issues = issues
	for _, f := range effects {
		st.coreEffect(issue, before.Owner, e.At, f)
	}
	if e.Kind == workflow.EventReport {
		for _, t := range before.Tasks {
			st.answerRound(issue, e.At, next, t)
		}
	}
}

// coreEffect gives the table each Open, Close and Moot of the core, a round obligation's Moot among
// them (the core's end of a round: endRound, rejoinAttester), and a round effect as the Open of its
// round obligation (roundOpen), owed by the issue's owner; every other effect is an effect of the
// step (LEGION 2026-12-19 07:21:25Z; the copy's coreEffect).
func (st *workflowRouting) coreEffect(issue, owner string, at core.Time, f workflow.Effect) {
	switch f.Kind {
	case workflow.EffectOpen:
		st.give(OpenEvent(at, f.Open))
	case workflow.EffectClose:
		st.give(CloseEvent(at, f.Close))
	case workflow.EffectMoot:
		st.give(MootEvent(at, f.Moot))
	case workflow.EffectRound:
		st.give(OpenEvent(at, roundOpen(issue, owner, f)))
	default:
		st.effects = append(st.effects, WorkflowEffect{Part: PartWorkflow, Issue: issue, Workflow: f})
	}
}

// roundOpen is the Open of the round obligation the round effect f of the core of issue asks for,
// owed by owner, the issue's owner (its architect): kind round, subject workflow.RoundSubject,
// episode the effect's id, which the task keeps as its Round, with core.StartBound, R7's "s + 1
// minute, the start limit" (INFRA-6532 spec R7's row "A reviewer's completion leaves a review round
// that answers nothing"; the copy's roundOpen).
func roundOpen(issue, owner string, f workflow.Effect) core.Open {
	return core.Open{Kind: string(workflow.EffectRound), Subject: workflow.RoundSubject(issue, f.Owe.Task),
		Episode: int64(f.ID), Owner: owner, WorkLimit: core.StartBound}
}

// answerRound closes answered the round obligation of task t, of the issue state before a report,
// where the core's step, which left next, cleared the episode t held: the reviewer's completion
// clears it (clearRound) before its round settles, LEGION's "closes it on the next report of that
// task by that role" (the copy's answerRound and cleared). An episode the same step mooted is gone
// by then, and the close is late.
func (st *workflowRouting) answerRound(issue string, at core.Time, next workflow.State, t workflow.Task) {
	if t.Round == 0 {
		return
	}
	if i := slices.IndexFunc(next.Tasks, func(n workflow.Task) bool { return n.ID == t.ID }); i >= 0 && next.Tasks[i].Round == t.Round {
		return
	}
	st.give(CloseEvent(at, core.Close{Kind: string(workflow.EffectRound), Subject: workflow.RoundSubject(issue, t.ID),
		Episode: t.Round, Outcome: core.Answered}))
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
	if ref.Kind == workflow.ObligationStep || ref.Kind == "start" || ref.Kind == workflow.ObligationTechnicalRead {
		if issue, _, cut := strings.Cut(ref.Subject, "/"); cut {
			st.core(issue, workflow.NewWorkPoint(at, ref.Kind, ref.Subject, ref.Episode))
		}
	}
	if ref.Kind == workflow.ObligationTechnicalRead {
		st.give(TableEvent{Kind: tableRetryWork, At: at, Ref: ref})
		return
	}
	st.give(OwnerCheckEvent(at, ref))
}
