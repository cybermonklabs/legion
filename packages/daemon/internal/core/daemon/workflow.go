package daemon

import (
	"cmp"
	"slices"
	"strconv"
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
//   - A read the core asks (read_attestations) and a join it asks (join) are obligations of the
//     step (LEGION 2026-12-17 22:45Z part (c)): each passes on, and the table gets its Open (kind
//     read or join, askedOpen), owed by the issue's Owner under core.DeliverBound, unless it holds
//     an entry of that kind and subject. After each step of the issue's core, before that core's
//     effects, the step ends each read and join of the issue the table held from the issue's new
//     state (askedEnds): a read closes answered once a read of its task's own head stands, a join
//     closes joined once its task no longer waits for it, and either is withdrawn (EntrySuperseded)
//     once it is no longer the one asked.
//   - The runner gives the table only point events: an obligation is opened, closed or withdrawn
//     only by its core's effect, or by the step for a read or a join, and its owner is checked only
//     after its core's step. Every effect of the table is an effect of the step, but AtWorkPoint.
//   - At the work point of a step or held start the workflow core opened, the core of that issue
//     gets workflow.NewWorkPoint first, and its Open, Close and Moot go to the table; at the work
//     point of a read or a join, the end the issue's state gives goes to the table (asked). Then the
//     table gets the owner check, so a wait ended at its work point tells no one.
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

// workflowRouting holds one workflow step under way.
type workflowRouting struct {
	l       Limits
	s       WorkflowState
	effects []WorkflowEffect
}

// ObligationRead is the kind of the obligation the step opens for a read of a task's own head the
// workflow core asks (read_attestations); ObligationJoin, for a join it asks (join).
const (
	ObligationRead = "read"
	ObligationJoin = "join"
)

// readSubject is the subject of the read r of issue: <issue>/<task>/<position>/read/<attempt>/<entry>.
func readSubject(issue string, r workflow.ReadInputs) string {
	return issue + "/" + r.Task + "/" + strconv.FormatInt(r.Position, 10) + "/read/" +
		strconv.FormatInt(r.Attempt, 10) + "/" + strconv.FormatInt(r.Entry, 10)
}

// joinSubject is the subject of the join j of issue: <issue>/<task>/<place>/join/<attempt>.
func joinSubject(issue string, j workflow.Join) string {
	return issue + "/" + j.Task + "/" + strconv.FormatInt(j.Place, 10) + "/join/" + strconv.FormatInt(j.Attempt, 10)
}

// askedOpen is the Open of the read or join the core's effect f asks, owed by owner under
// core.DeliverBound, its episode the effect's ID. Any other effect asks for none.
func askedOpen(issue, owner string, f workflow.Effect) (core.Open, bool) {
	switch f.Kind {
	case workflow.EffectReadInputs:
		return core.Open{Kind: ObligationRead, Subject: readSubject(issue, f.Inputs), Episode: int64(f.ID),
			Owner: owner, WorkLimit: core.DeliverBound}, true
	case workflow.EffectJoin:
		return core.Open{Kind: ObligationJoin, Subject: joinSubject(issue, f.Join), Episode: int64(f.ID),
			Owner: owner, WorkLimit: core.DeliverBound}, true
	}
	return core.Open{}, false
}

// holds says whether t holds an entry of kind and subject.
func holds(t Table, kind, subject string) bool {
	return slices.ContainsFunc(t.Entries, func(x Entry) bool { return x.ID.Kind == kind && x.ID.Subject == subject })
}

// issueIndex is the index of issue in issues, sorted by Issue, and whether issues holds it.
func issueIndex(issues []workflow.State, issue string) (int, bool) {
	return slices.BinarySearchFunc(issues, issue, func(s workflow.State, issue string) int {
		return cmp.Compare(s.Issue, issue)
	})
}

// core steps the core of issue. The owner of the reads and joins it asks is the issue's Owner, which
// the core does not write. The ends of the reads and joins the table held go to the table before
// the core's effects, so a read or join the step asks again of the same subject finds the ended one
// gone (holds).
func (st *workflowRouting) core(issue string, e workflow.Event) {
	i, found := issueIndex(st.s.Issues, issue)
	if !found {
		return
	}
	owner := st.s.Issues[i].Owner
	next, effects := workflow.Step(st.s.Issues[i], e)
	ends := askedEnds(next, issue, st.s.Table.Entries)
	issues := slices.Clone(st.s.Issues)
	issues[i] = next
	st.s.Issues = issues
	for _, f := range ends {
		st.coreEffect(issue, owner, e.At, f)
	}
	for _, f := range effects {
		st.coreEffect(issue, owner, e.At, f)
	}
}

// coreEffect routes f, an effect of the core of issue, owned by owner. A read or a join the core asks
// passes on, and the table gets its Open unless it holds an entry of its kind and subject: the core
// asks a read again in each step until it is answered, and a carried join asks again with a new ID,
// and the table's episode rule would make each of them a second entry.
func (st *workflowRouting) coreEffect(issue, owner string, at core.Time, f workflow.Effect) {
	switch f.Kind {
	case workflow.EffectOpen:
		st.give(OpenEvent(at, f.Open))
	case workflow.EffectClose:
		st.give(CloseEvent(at, f.Close))
	case workflow.EffectMoot:
		st.give(MootEvent(at, f.Moot))
	default:
		st.effects = append(st.effects, WorkflowEffect{Part: PartWorkflow, Issue: issue, Workflow: f})
		if o, ok := askedOpen(issue, owner, f); ok && !holds(st.s.Table, o.Kind, o.Subject) {
			st.give(OpenEvent(at, o))
		}
	}
}

// subjectTask is the task a read's or join's subject names: its parts between the issue's and the
// last n, joined by "/"; "" where it has fewer than n+2 parts.
func subjectTask(parts []string, n int) string {
	if len(parts) < n+2 {
		return ""
	}
	return strings.Join(parts[1:len(parts)-n], "/")
}

// askedClose is the Close of ref at outcome o, as a workflow effect, so it takes the core's Close path.
func askedClose(ref ID, o core.Outcome) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectClose,
		Close: core.Close{Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode, Outcome: o}}
}

// askedMoot is the Moot of ref by w, as a workflow effect, so it takes the core's Moot path.
func askedMoot(ref ID, w core.Withdrawal) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectMoot,
		Moot: core.Moot{Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode, By: w}}
}

// askedEnd is how the state s of issue (found: whether the step holds it) ends the read or join ref.
// A read closes answered where its task, found by the id its subject names, has a read of its own
// head that stands (workflow.OwnHeadCovered); it is withdrawn (EntrySuperseded) where it is no longer
// the read asked: its task gone, or its position, its join attempt or the entry of its run at that
// position not the subject's. A join is withdrawn where its task is gone or its join attempt is not
// the subject's, and closes joined where its task no longer waits for the join. Otherwise neither,
// and at its work point the owner check tells its owner.
func askedEnd(s workflow.State, found bool, issue string, ref ID) (workflow.Effect, bool) {
	switch ref.Kind {
	case ObligationRead:
		t, ok := workflow.TaskOf(s.Tasks, subjectTask(strings.Split(ref.Subject, "/"), 4))
		if found && ok && workflow.OwnHeadCovered(t) {
			return askedClose(ref, core.Answered), true
		}
		run, ran := workflow.LatestRunAt(s.Runs, t.ID, t.At)
		if !found || !ok || !ran || readSubject(issue, workflow.ReadInputs{Task: t.ID, Attempt: t.JoinAttempt,
			Position: t.At, Entry: run.Entry}) != ref.Subject {
			return askedMoot(ref, core.EntrySuperseded), true
		}
	case ObligationJoin:
		parts := strings.Split(ref.Subject, "/")
		t, ok := workflow.TaskOf(s.Tasks, subjectTask(parts, 3))
		if !found || !ok || strconv.FormatInt(t.JoinAttempt, 10) != parts[len(parts)-1] {
			return askedMoot(ref, core.EntrySuperseded), true
		}
		if t.Wait != workflow.WaitJoin {
			return askedClose(ref, core.Joined), true
		}
	}
	return workflow.Effect{}, false
}

// askedEnds is the end (askedEnd) of each read and join of issue in held, the table's entries before
// the core's step, from s, the issue's state after it, in the table's order. An obligation closes at
// its work outcome whenever that comes (R7, R14), so the step does not wait for the work point.
func askedEnds(s workflow.State, issue string, held []Entry) []workflow.Effect {
	var ends []workflow.Effect
	for _, x := range held {
		if is, _, cut := strings.Cut(x.ID.Subject, "/"); !cut || is != issue {
			continue
		}
		if f, ok := askedEnd(s, true, issue, x.ID); ok {
			ends = append(ends, f)
		}
	}
	return ends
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
	switch ref.Kind {
	case workflow.ObligationStep, "start":
		if issue, _, cut := strings.Cut(ref.Subject, "/"); cut {
			st.core(issue, workflow.NewWorkPoint(at, ref.Kind, ref.Subject, ref.Episode))
		}
	case ObligationRead, ObligationJoin:
		if issue, _, cut := strings.Cut(ref.Subject, "/"); cut {
			st.asked(issue, at, ref)
		}
	}
	st.give(OwnerCheckEvent(at, ref))
}

// asked routes, at the work point of the read or join ref of issue, its end from the issue's state
// (askedEnd).
func (st *workflowRouting) asked(issue string, at core.Time, ref ID) {
	i, found := issueIndex(st.s.Issues, issue)
	var s workflow.State
	if found {
		s = st.s.Issues[i]
	}
	if f, ok := askedEnd(s, found, issue, ref); ok {
		st.coreEffect(issue, s.Owner, at, f)
	}
}
