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
	// Now is the engine's clock: the source time of each event the engine raises in its fact's
	// transaction (Events: settle, agent_available, settle_start, await_agent), which the runner
	// stores beside its runner time.
	Now() time.Time
	// StartStep starts role's step of task as a move's start does, its task composed by the engine
	// from where the work stands, handoff, the row of the report the step follows, and reason; the
	// start names owed, the owe_task effect it carries out, or the start obligation of an await_agent,
	// whose start keeps its wait from agentWaitSince, the moment that await holds it from (zero for
	// an owe_task), and starts its claim in a session of its own where fresh (the owe's Fresh). If
	// the deployment no longer lists the step's model, the engine records and sends the refusal,
	// returns false and leaves the obligation open.
	StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
		from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
		fresh bool) (bool, error)
	StartAuxiliaryStep(context.Context, pgx.Tx, record.Issue, record.StepPlace, claim.Role, claim.Token, int64,
		record.AuxiliaryRead, record.ObligationRef, uint64) (bool, error)
	// EnterStep moves task into place, the core's choice, whose phase is to, through the engine's own
	// move, and starts its step there with all a move into a phase starts beside it, naming owed with
	// agentWaitSince as StartStep does; the end of the run the task left stays the one the core
	// named. It returns false if the move stands but the deployment no longer lists the model.
	EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, to phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
		credit workflow.SignOffCredit, retro workflow.RetroBesideMerge, clear record.SignOff) (bool, error)
	// CloseHeld says whether a merge GitHub already made waits in merging rather than closing at the
	// move into merging: a link of the issue's set holds its close, or the boot has not taken the links.
	CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	// TellCloseHolds tells the architect of each link of the issue's set that holds the close of a
	// merge already made, once each.
	TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// SendOwedEntryOfStep sends the claim of run, which is behind its entry, the task of that entry;
	// fresh, a retry's Fresh, starts the claim in a session of its own (workflow.Owe.Fresh), and
	// reason, a retry's reason (workflow.Owe.Reason), is named last in the work sent.
	SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
		owed record.ObligationRef, obligationGeneration uint64, fresh bool, reason string) error
	// CarryReturn carries each open defect of the issue's generation that no change carries yet for
	// task, which a move back out of its retro or its merge returns (the core's carry_defects): the
	// start of the place it reaches names them.
	CarryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error
	// WriteIssue is the engine's one writer of an issue, which derives where it stands from its tasks.
	WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// HoldForSinks holds the issue for its plan's unrecorded needs, where its plan of two or more
	// tasks records no needs, no one task merges and its change has not merged (record.SinksHold),
	// and answers the hold's words and whether it is so held, telling its architect once and
	// logging the hold's beginning once (record.HoldPlanSinks).
	HoldForSinks(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, bool, error)
	// RefusedForSinks logs the one line of a completion of the issue refused for that hold, naming
	// the issue and the version of its plan.
	RefusedForSinks(ctx context.Context, issue record.Issue, version record.PlanVersion)
	// PutTaskStanding writes the issue where its tasks put it once a task moved, or its wait went
	// into or out of a verifying, with the status of the phase it entered.
	PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error
	// FirstStepLost says whether the deployment lists no model for the plan role of the first step
	// of task, on stored, the plan of issue's generation (the engine's Walk.lostAt at step 1): the
	// loader's Task.FirstStepAvailability of a task that waits for its needs.
	FirstStepLost(issue record.Issue, stored *record.StoredPlan, task string) bool
	// WriteReadyStart writes op, one operation of a ready task's first start the core selected
	// (workflow.EffectStartReady), on stored, the plan of issue's generation as the carrier read it:
	// the stop of a lost first step, the task's branch followed by its first start (the core's
	// ready_first_start, applied in the same transaction), the hold of that start for the issue's
	// open children, or the task's move to its first step and the start there. It judges nothing
	// of readiness, the hold or the stop.
	WriteReadyStart(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, op workflow.ReadyOp) error
	// RecordPass counts a move of task back from one phase to another as the engine counts one, its
	// pair among it, and fires the deployment's hooks that count it, unless its start waits.
	RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error
	// JudgeClose judges again the close of an issue in verifying.
	JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// NameStepEnd names how the run of the step at place ended, which the fact's settle writes.
	NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string, pull *record.StepPullRequest) error
	// ReportEndedStep adds a completion's handoff record to the record of a run already ended.
	ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error
	// RateRetro writes the retro's rating of the plan onto the record of task's retro.
	RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error
	// ReadMergeStateOnCommit asks GitHub's merge state of a pull request once the transaction commits.
	ReadMergeStateOnCommit(ctx context.Context, repo string, number int)
	// LinkedPullRequests is each open linked pull request the issue's roles work beside own.
	LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error)
	// LeftBehind says whether pr is a pull request its issue left behind on another repository,
	// which no reader of the issue's work takes as the issue's.
	LeftBehind(issue *record.Issue, pr *record.PullRequest) bool
	// PutLinkedDecision writes the review decision a linked pull request holds of its own.
	PutLinkedDecision(ctx context.Context, tx pgx.Tx, repo string, number int, decision *record.ReviewDecision) error
	// HeadChecks is the line of each check run GitHub reported on a pull request's head.
	HeadChecks(pr record.PullRequest) string
	// ProvenReview is the head a run proves a review read, "" for none.
	ProvenReview(run record.Run) string
	// TaskWorker is the claim of the worker on role's step of task.
	TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error)
	// ChildrenOpen is each open Dispatch child under issue that holds a phase's start.
	ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error)
	// AttestationReport is the report of an attesting step's completion, as the engine tells it.
	AttestationReport(issue record.Issue, row record.PhaseRow) string
	// WorkingCopyArg is the working copy a task names for a pull request on branch.
	WorkingCopyArg(issue record.Issue, branch string) string
	// CommentReviews is the project's `review_on_github: comment` (workflow.Config.CommentReviews),
	// which the loader gives every pull request (workflow.PullRequest.CommentReviews).
	CommentReviews() bool
	// RepositoryRenames is the deployment's repository equivalence, under which Events.PullRequest
	// finds the stored row of an event's pull request (storedPullRequest).
	RepositoryRenames() ghrepo.Renames
	// Enqueue queues payload for issue now, as the engine queues its own rows.
	Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error
	// ReadForward queues the read a pass of task waits for (the core's read_forward): of its own
	// open pull request at head to, whether only merges of main lead from from to it, unless the
	// pull request already holds that observation (record.ForwardMergeRead.Carry).
	ReadForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.TaskID, from, to string) error
	// FactOpen says whether ctx carries one of the engine's facts already, a handler's.
	FactOpen(ctx context.Context) bool
	// AwaitChildren keeps the start on the core's selected children, without repeating its notice.
	AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, start, from phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason, cause string, open []record.OpenChild) error
	// StartWaitedStep starts role's step of task, which waited for its agent, with the start its
	// wait kept on the task's row whole (record.PlanTask.WaitedStart), naming owed: the start of an
	// owe_task the core made from its agent wait (workflow.Owe.FromAgentWait); fresh, the held start's
	// Fresh, starts the claim in a session of its own.
	StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64, fresh bool) error
	// StartHandedStep starts role's step of task, the start the engine handed the core (Events.Start)
	// in the fact this apply settles, whole as the engine made it, with the marks of owed, the
	// owe_task the core made of it at once because its agent was free (workflow.Owe.FromAgentWait).
	StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64) error
	// ReleaseHeldStep makes the rest of the release of task, held before its retro for its children,
	// that the core decided and Save wrote running again: the phase's status, the issue, the slot it
	// may owe, its movement and the start of its retro, or of its merge beside it, naming owed with
	// agentWaitSince as StartStep does.
	ReleaseHeldStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, owed record.ObligationRef, obligationGeneration uint64,
		agentWaitSince time.Time, credit workflow.SignOffCredit, retro workflow.RetroBesideMerge, clear record.SignOff) error
	// EndRun ends run, an open run of issue the core's settle found over, with the end the fact
	// named for it, else stopped.
	EndRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run) error
	EndAuxiliaryStep(context.Context, pgx.Tx, record.Run, string, string, string) error
	// TreeWaits says whether the issue's tree runs nothing yet for a cause other than its linger:
	// its root waits in the line for the promotion that opens its tree, or the record holds no root.
	TreeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	// MergeCannotLand says whether the issue's own merge can no longer land in its tree's linger
	// (the engine's mergeCanLand false, from the fact the settle follows): the core reads it only
	// for a merge run while the tree lingers (State.MergeCannotLand).
	MergeCannotLand(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	// OpenFact and SettleFact hold an apply to the engine's rules over a whole fact, the end of each
	// step's run it leaves over among them, without which the engine starts no step.
	OpenFact(ctx context.Context) context.Context
	SettleFact(ctx context.Context, tx pgx.Tx) error
	// WriteEntryRetro delivers a selected retro when no move writer claimed it.
	WriteEntryRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, retro workflow.RetroBesideMerge) error
	// EntryFacts reads the moved task's post-start observation; WriteEntryForward carries its
	// selected operations without choosing another pull request or judging whether an ask is owed.
	EntryFacts(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, entry workflow.EntryApplied, into *workflow.State) error
	WriteEntryForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ops []workflow.MergeForwardOp) error
	// TakesForCore is ctx marked as the carrier of the core's take_merge: the step that took the
	// merge selected the tasks it made ready, so the engine's write of the take selects none, and a
	// fact selects them once.
	TakesForCore(ctx context.Context) context.Context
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

// SettleFact runs the starts still queued, and then settles the engine's fact where the apply opened
// it, after its last carrier (corerun.Core.SettleFact). A fact a handler opened is settled by that
// fact. A move runStarts left for the take of a merge that no take claimed fails the apply, naming
// its task and place: nothing else writes that move.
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
	if err := c.finishEntries(ctx, tx, q); err != nil {
		return err
	}
	if !q.owns {
		return nil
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
// decides what the record holds then. The owner's sign-off (sign_off) spends none either: a refused
// one leaves its fact unspent, so the fact again judges the record as it stands then, and a taken
// one is in the record (the acceptance's sign-off, and the move it made), which a sign-off again
// finds. Nor do the ready events (ready, ready_first_start): their keys name them for tracing
// alone, a task they started waits no more, so a replay starts nothing again, and a later trigger
// under the same key selects what the record holds then. Every other event always spends its key.
func (Core) Spent(e workflow.Event, _, next workflow.State) bool {
	switch e.Kind {
	case workflow.EventEntryApplied:
		return true
	case workflow.EventSettle, workflow.EventSettleStart, workflow.EventAgentAvailable, workflow.EventAwaitAgent, workflow.EventSignOff,
		workflow.EventReady, workflow.EventReadyFirstStart:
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
		if f.Close.Kind == workflow.ObligationStep || f.Close.Kind == "start" {
			view.Ends = core.EffectID(f.Close.Episode)
		}
	case workflow.EffectMoot:
		view.Keep = true
		if f.Moot.Kind == workflow.ObligationStep || f.Moot.Kind == "start" {
			view.Ends = core.EffectID(f.Moot.Episode)
		}
	case workflow.EffectRefuse:
	case workflow.EffectRound:
		// Main's engine tells nobody of a review round that moved nothing, and no obligation
		// is opened on one, so the round sends nothing.
	case workflow.EffectAwaitAgent:
		view.Keep, view.Carry = f.Owe.AuxiliaryRead != nil, f.Owe.AuxiliaryRead == nil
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
	// Recorded: the report's key was spent by an earlier apply (corerun.Result.Repeat),
	// HANDOFF_ALREADY_RECORDED.
	Recorded bool
	// Refusal is the refusal the step answered, nil for none.
	Refusal *workflow.Refusal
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
