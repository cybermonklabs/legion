package workflowcore

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Name is the name the runner keeps the workflow core's rows under.
const Name = "workflow"

// Engine is what the adapter reuses of the engine's writes (internal/workflow), so a start, a send
// or an issue written here is the one the engine writes. The adapter declares it rather than
// importing the engine, whose own tests build the runner over their engine; *workflow.Engine
// satisfies it.
type Engine interface {
	// StartStep starts role's step of task as a move's start does, its task composed by the engine
	// from where the work stands and handoff, the row of the report the step follows.
	StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
		from phase.Phase, movedBack bool) error
	// SendOwedEntryOfStep sends the claim of run, which is behind its entry, the task of that entry.
	SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run) error
	// WriteIssue is the engine's one writer of an issue, which derives where it stands from its tasks.
	WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// JudgeClose judges again the close of an issue in verifying.
	JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// OpenFact and SettleFact hold an apply to the engine's rules over a whole fact, the end of each
	// step's run it leaves over among them, without which the engine starts no step.
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
}

// Core is the workflow core's adapter to the runner: it loads an issue's State from the daemon's
// tables, writes the difference a step makes back to them, and carries the core's effects into the
// daemon's durable queues through flow, the engine's writes.
type Core struct {
	store record.Store
	flow  Engine
}

var _ corerun.Core[workflow.State, workflow.Event, workflow.Effect] = Core{}
var _ corerun.Settler = Core{}

// New is the adapter over records, reusing flow's writes.
func New(records record.Store, flow Engine) Core {
	return Core{store: records, flow: flow}
}

// OpenFact opens one of the engine's facts for an apply (corerun.Settler).
func (c Core) OpenFact(ctx context.Context) context.Context { return c.flow.OpenFact(ctx) }

// SettleFact settles the engine's fact an apply opened, after its last carrier (corerun.Settler).
func (c Core) SettleFact(ctx context.Context, tx pgx.Tx) error { return c.flow.SettleFact(ctx, tx) }

// Runner is the runner of the workflow core's step through c on pool.
func Runner(pool store.TxPool, c Core) *corerun.Runner[workflow.State, workflow.Event, workflow.Effect] {
	return corerun.New(pool, workflow.Step, corerun.Core[workflow.State, workflow.Event, workflow.Effect](c))
}

// DeliveredKey is the key the delivery of the task owe effect id owed is applied under.
func DeliveredKey(id core.EffectID) string { return "delivered:" + strconv.FormatInt(int64(id), 10) }

func (Core) Name() string { return Name }

func (Core) At(e workflow.Event, at core.Time) workflow.Event {
	e.At = at
	return e
}

func (Core) Minted(s workflow.State) core.EffectID { return s.LastEffect }

// Spent: a report spends its key where the step applied it, refusals marked spent among them
// (Applied gains the key); a delivery and a restart always do.
func (Core) Spent(e workflow.Event, _, next workflow.State) bool {
	if e.Kind != workflow.EventReport {
		return true
	}
	for _, a := range next.Applied {
		if a.Key == e.Report.Key {
			return true
		}
	}
	return false
}

// Effect: an owed task is carried to the start queue and kept until its delivery or the close or
// moot of its wait settles it, a notice is carried, and an obligation effect is kept for the
// composed step, which holds the obligation table.
func (Core) Effect(f workflow.Effect) corerun.Effect {
	view := corerun.Effect{ID: f.ID, Kind: string(f.Kind)}
	switch f.Kind {
	case workflow.EffectOweTask, workflow.EffectOweEntry:
		view.Carry, view.Keep = true, true
	case workflow.EffectStop, workflow.EffectNotice:
		view.Carry = true
	case workflow.EffectOpen:
		view.Keep = true
	case workflow.EffectClose:
		view.Keep = true
		if f.Close.Kind == workflow.ObligationStep {
			view.Ends = core.EffectID(f.Close.Episode)
		}
	case workflow.EffectMoot:
		view.Keep = true
		if f.Moot.Kind == workflow.ObligationStep {
			view.Ends = core.EffectID(f.Moot.Episode)
		}
	}
	return view
}

func (Core) Names(e workflow.Event) core.EffectID {
	if e.Kind == workflow.EventDelivered {
		return e.Effect
	}
	return 0
}

// Deliver is never called: the workflow core keeps no deadline, the composed step holds them.
func (Core) Deliver(workflow.Effect) workflow.Event { return workflow.Event{} }

// Answer is what the completion route answers for one apply of a report.
type Answer struct {
	// Recorded: the report's key was spent by an earlier apply, HANDOFF_ALREADY_RECORDED.
	Recorded bool
	// Refusal is the refusal the step answered, nil for none.
	Refusal *workflow.Refusal
}

// AnswerOf is the answer of result: a repeat is recorded, whatever the first apply answered, and
// otherwise the answer is the step's last effect where that is a refusal.
func AnswerOf(result corerun.Result[workflow.Effect]) Answer {
	if result.Repeat {
		return Answer{Recorded: true}
	}
	if n := len(result.Effects); n > 0 && result.Effects[n-1].Kind == workflow.EffectRefuse {
		refusal := result.Effects[n-1].Refuse
		return Answer{Refusal: &refusal}
	}
	return Answer{}
}
