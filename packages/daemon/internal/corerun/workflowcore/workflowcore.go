package workflowcore

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Name is the name the runner keeps the workflow core's rows under.
const Name = "workflow"

// Engine is what the adapter reuses of the engine (internal/workflow), so a start, a send, a step
// record or an issue written here is the one the engine writes, and a fact read here is the one
// the engine reads. The adapter declares it rather than importing the engine, whose own tests
// build the runner over their engine; *workflow.Engine satisfies it.
type Engine interface {
	Now() time.Time
	StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
		from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
		fresh bool) (bool, error)
	EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, to phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time) (bool, error)
	CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
		owed record.ObligationRef, obligationGeneration uint64, fresh bool, reason string) error
	CarryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error
	WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	HoldForSinks(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error)
	RefusedForSinks(ctx context.Context, issue record.Issue, version record.PlanVersion)
	PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, taskFinished bool) error
	StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error
	RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error
	JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string, pull *record.StepPullRequest) error
	ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error
	RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error
	ReadMergeStateOnCommit(ctx context.Context, repo string, number int)
	LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error)
	LeftBehind(issue *record.Issue, pr *record.PullRequest) bool
	PutLinkedDecision(ctx context.Context, tx pgx.Tx, repo string, number int, decision *record.ReviewDecision) error
	HeadChecks(pr record.PullRequest) string
	ProvenReview(run record.Run) string
	TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error)
	ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error)
	AttestationReport(issue record.Issue, row record.PhaseRow) string
	WorkingCopyArg(issue record.Issue, branch string) string
	CommentReviews() bool
	RepositoryRenames() ghrepo.Renames
	Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error
	ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string) error
	FactOpen(ctx context.Context) bool
	AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, start, from phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason, cause string) error
	StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64, fresh bool) error
	StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64) error
	ReleaseHeldStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, owed record.ObligationRef, obligationGeneration uint64,
		agentWaitSince time.Time) error
	EndRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run) error
	TreeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	MergeCannotLand(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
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

// New is the adapter over records, reusing flow's writes.
func New(records record.Store, flow Engine) Core {
	return Core{store: records, flow: flow}
}

// OpenFact opens the apply's queue of starts and, unless ctx carries a fact of the engine already
// (an event a handler of that fact raised), one of the engine's facts, which SettleFact settles
// (corerun.Core.OpenFact).
// Every apply gets its own queue and phase rows, including an ApplyIn called by another apply.
func (c Core) OpenFact(ctx context.Context) context.Context {
	if c.flow.FactOpen(ctx) {
		return withStarts(ctx, false)
	}
	return withStarts(c.flow.OpenFact(ctx), true)
}

// SettleFact runs the starts still queued, then starts each task a move past a task's last step
// made ready (runReady), and then settles the engine's fact where the apply opened it, after its
// last carrier (corerun.Core.SettleFact). A fact a handler opened is settled by that fact. A move
// runStarts left for the take of a merge that no take claimed fails the apply, naming its task and
// place: nothing else writes that move.
func (c Core) SettleFact(ctx context.Context, tx pgx.Tx) error {
	q, err := c.runStarts(ctx, tx)
	if err != nil {
		return err
	}
	if len(q.moves) > 0 {
		task := slices.Min(slices.Collect(maps.Keys(q.moves)))
		m := q.moves[task]
		return fmt.Errorf("settle %s: the step moved task %s into place %d, %s, and no take of a merge claimed that move", m.subject, task, m.at, m.state)
	}
	if err := c.runReady(ctx, tx); err != nil || !q.owns {
		return err
	}
	return c.flow.SettleFact(ctx, tx)
}

// Runner applies each event through the owner's composed workflow step, under the default limits.
func Runner(pool corerun.Pool, c Core) *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](pool, composedCore{Core: c, step: stepWorkflow})
}

// RunnerUnder is Runner with the composed step under limits in place of the default ones, which
// the proofs hold for as they hold for every value: the daemon of a test that waits on the real
// clock for a work point to come due gives it a shorter work limit (the daemon's
// overrides.coreLimits).
func RunnerUnder(pool corerun.Pool, c Core, limits composed.Limits) *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	step := func(s composed.WorkflowState, e composed.WorkflowEvent) (composed.WorkflowState, []composed.WorkflowEffect) {
		return composed.StepWorkflow(limits, s, e)
	}
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](pool, composedCore{Core: c, step: step})
}

// DeliveredKey is the key the delivery of the task owe effect id owed is applied under.
func DeliveredKey(id core.EffectID) string { return "delivered:" + strconv.FormatInt(int64(id), 10) }

func (Core) Name() string { return Name }

// At gives the core's step e at runner time at, and answers e's own time, its source time, which the
// runner stores beside the runner time (corerun.Core.At).
func (Core) At(e workflow.Event, at core.Time) (workflow.Event, core.Time) {
	source := e.At
	e.At = at
	return e, source
}

func (Core) Minted(s workflow.State) core.EffectID { return s.LastEffect }

// Spent: a report spends its key where the step applied it, refusals marked spent among them
// (Applied gains the key). The events the engine's settle of a fact hands the core (Events.Settle,
// Events.AgentAvailable and Events.Start: settle, agent_available and await_agent) spend none:
// each decides from the record as it stands, which keeps what it decided (an ended run is open no
// more, a released retro is held no more, a queued join is queued, a wait for an agent is the
// core's), so the same event again decides nothing more, and a later one under the same key
// decides what the record holds then. Every other event always spends its key.
func (Core) Spent(e workflow.Event, _, next workflow.State) bool {
	switch e.Kind {
	case workflow.EventSettle, workflow.EventSettleStart, workflow.EventAgentAvailable, workflow.EventAwaitAgent:
		return false
	case workflow.EventReport:
	default:
		return true
	}
	for _, a := range next.Applied {
		if a.Key == e.Report.Key {
			return true
		}
	}
	return false
}

// Effect: an obligation effect is kept for the composed step, which holds the obligation table; a
// refusal is the answer alone (AnswerOf); a round is dropped. Every other kind is carried, and
// Carry hands it to the one carrier of its kind (carriers), or refuses it where no carrier takes
// it, so a kind nothing names fails its apply rather than vanishing. An owed task is also kept
// until its delivery or the close or moot of its wait settles it, but for an owed entry a stale
// refusal sends again (Owe.Resent), which opens no wait and is carried alone.
func (Core) Effect(f workflow.Effect) corerun.Effect {
	view := corerun.Effect{ID: f.ID, Kind: string(f.Kind)}
	switch f.Kind {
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
	case workflow.EffectRefuse:
	case workflow.EffectRound:
	case workflow.EffectOweTask, workflow.EffectOweEntry:
		view.Carry, view.Keep = true, !f.Owe.Resent
	default:
		view.Carry = true
	}
	return view
}

func (Core) Names(e workflow.Event) core.EffectID {
	if e.Kind == workflow.EventDelivered {
		return e.Effect
	}
	return 0
}

// Answer is what the completion route answers for one apply of a report.
type Answer struct {
	Recorded bool
	Refusal  *workflow.Refusal
}

// AnswerOf is the answer of result: a repeat is recorded, whatever the first apply answered;
// otherwise the answer is the step's last effect where that is a refusal, the step's own
// HANDOFF_ALREADY_RECORDED refusal of a merger's repeat its receipt holds among them, which leaves
// its key unspent.
func AnswerOf(result corerun.Result[composed.WorkflowEffect]) Answer {
	if result.Repeat {
		return Answer{Recorded: true}
	}
	for i := len(result.Effects) - 1; i >= 0; i-- {
		effect := result.Effects[i]
		if effect.Part != composed.PartWorkflow {
			continue
		}
		if effect.Workflow.Kind == workflow.EffectRefuse {
			refusal := effect.Workflow.Refuse
			return Answer{Refusal: &refusal}
		}
		break
	}
	return Answer{}
}
