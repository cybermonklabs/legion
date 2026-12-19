package workflowcore

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/store"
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
	// start names owed, the owe_task effect it carries out. It answers false where it started
	// nothing: the deployment no longer defines the step's role or model, the refusal is recorded
	// and told, and the obligation stays open.
	StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
		from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64) (bool, error)
	// StartRerunStep starts role's step of task at place again in place while the task stands at its
	// merge (the core's rerun of a stale step: INFRA-3570 S3, R13, R24), the task kept where it
	// stands, told reason, naming owed. It answers false where it started nothing, as StartStep.
	StartRerunStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, role claim.Role, reason string,
		owed record.ObligationRef, obligationGeneration uint64) (bool, error)
	// EnterStep moves task into place, the core's choice, whose phase is to, through the engine's own
	// move, and starts its step there with all a move into a phase starts beside it, naming owed;
	// the end of the run the task left stays the one the core named. It answers false where the move
	// stands but the step started nothing: the deployment no longer defines its role or model.
	EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, to phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64) (bool, error)
	// CloseHeld says whether a merge GitHub already made waits in merging rather than closing at the
	// move into merging: a link of the issue's set holds its close, or the boot has not taken the links.
	CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)
	// TellCloseHolds tells the architect of each link of the issue's set that holds the close of a
	// merge already made, once each.
	TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// SendOwedEntryOfStep sends the claim of run, which is behind its entry, the task of that entry.
	SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
		owed record.ObligationRef, obligationGeneration uint64) error
	// WriteIssue is the engine's one writer of an issue, which derives where it stands from its tasks.
	WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// PutTaskStanding writes the issue where its tasks put it once a task moved, with the status of
	// the phase it entered.
	PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error
	// StartReady starts, as the engine's move of a task past its last step does after it, each
	// task of the issue's plan that waits and whose needs are done, task having passed its last
	// step, a step of role.
	StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error
	// RecordPass counts a move of task back from one phase to another as the engine counts one, its
	// pair among it, and fires the deployment's hooks that count it, unless its start waits.
	RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error
	// JudgeClose judges again the close of an issue in verifying.
	JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error
	// NameStepEnd names how the run of the step at place ended, which the fact's settle writes.
	NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string) error
	// ReportEndedStep adds a completion's handoff record to the record of a run already ended.
	ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error
	// RateRetro writes the retro's rating of the plan onto the record of task's retro.
	RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error
	// ReadMergeStateOnCommit asks GitHub's merge state of a pull request once the transaction commits.
	ReadMergeStateOnCommit(ctx context.Context, repo string, number int)
	// LinkedPullRequests is each open linked pull request the issue's roles work beside own.
	LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error)
	// PutPullRequestReview writes the review record the core keeps of the pull request repo#number
	// (INFRA-3570 S3): the decision it holds of its own (nil for none), the newest deciding review it
	// consumed, and its approval as the task's own (nil for none).
	PutPullRequestReview(ctx context.Context, tx pgx.Tx, repo string, number int, seen record.ReviewOrder, decision *record.ReviewDecision,
		approval *record.Approval) error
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
	// AcceptancePart is the `Pull request:` line of the phase-finished notice that hands the
	// architect its acceptance of issue, own being the task's own pull request (nil for none), as
	// the engine names it (dispatch://INFRA-5910 decision 21); "" where it names none.
	AcceptancePart(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) (string, error)
	// WorkingCopyArg is the working copy a task names for a pull request on branch.
	WorkingCopyArg(issue record.Issue, branch string) string
	// RepositoryRenames is the deployment's repository equivalence, under which the loader spells the
	// task's own pull request as a pull request event spells it (Core.spelledAs).
	RepositoryRenames() ghrepo.Renames
	// Enqueue queues payload for issue now, as the engine queues its own rows.
	Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error
	// FactOpen says whether ctx carries one of the engine's facts already, a handler's.
	FactOpen(ctx context.Context) bool
	// AwaitChildren holds the start of start at the place the core moved task to on the issue's wait
	// on its open children, with the task that start would have given, telling no notice.
	AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, start, from phase.Phase, handoff record.PhaseRow,
		movedBack bool) error
	// StartWaitedStep starts role's step of task, which waited for its agent, with the start its
	// wait kept on the task's row whole (record.PlanTask.WaitedStart), naming owed: the start of an
	// owe_task the core made from its agent wait (workflow.Owe.FromAgentWait).
	StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64) error
	// StartHandedStep starts role's step of task, the start the engine handed the core (Events.Start)
	// in the fact this apply settles, whole as the engine made it, with the marks of owed, the
	// owe_task the core made of it at once because its agent was free (workflow.Owe.FromAgentWait).
	StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, owed record.ObligationRef,
		obligationGeneration uint64) error
	// ReleaseHeldStep makes the rest of the release of task, held before its retro for its children,
	// that the core decided and Save wrote running again: the phase's status, the issue, the slot it
	// may owe, its movement and the start of its retro, or of its merge beside it, naming owed.
	ReleaseHeldStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, owed record.ObligationRef, obligationGeneration uint64) error
	// EndRun ends run, an open run of issue the core's settle found over, with the end the fact
	// named for it, else stopped.
	EndRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run) error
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

// OpenFact opens the apply's queue of starts and, unless ctx carries a fact of the engine already
// (an event a handler of that fact raised), one of the engine's facts, which SettleFact settles
// (corerun.Settler).
func (c Core) OpenFact(ctx context.Context) context.Context {
	if c.flow.FactOpen(ctx) {
		return withStarts(ctx, false)
	}
	return withStarts(c.flow.OpenFact(ctx), true)
}

// SettleFact runs the starts still queued, then starts each task a move past a task's last step
// made ready (runReady), and then settles the engine's fact where the apply opened it, after its
// last carrier (corerun.Settler). A fact a handler opened is settled by that fact.
func (c Core) SettleFact(ctx context.Context, tx pgx.Tx) error {
	q, err := c.runStarts(ctx, tx)
	if err != nil {
		return err
	}
	if err := c.runReady(ctx, tx); err != nil || !q.owns {
		return err
	}
	return c.flow.SettleFact(ctx, tx)
}

// Runner applies each event through the owner's composed workflow step.
func Runner(pool store.TxPool, c Core) *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	adapter := composedCore{Core: c, step: stepWorkflow}
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](pool, adapter, adapter)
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
// (Applied gains the key). The events the engine's settle of a fact hands the core (Events.Settle
// and Events.AwaitAgent: settle, agent_available and await_agent) spend none: each decides from the
// record as it stands, which keeps what it decided (an ended run is open no more, a released retro
// is held no more, a queued join is queued, a wait for an agent is the core's), so the same event
// again decides nothing more, and a later one under the same key decides what the record holds
// then. Every other event always spends its key.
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

// Effect: an owed task is carried to the start queue and kept until its delivery or the close or
// moot of its wait settles it, but for an owed entry a stale refusal sends again (Owe.Resent),
// which opens no wait and is carried alone; every effect that writes or tells is carried; an
// obligation effect is kept for the composed step, which holds the obligation table, a round's
// Moot among them; a refusal is the answer alone. A round effect is neither carried nor kept: the
// composed route turns it into the Open of its round obligation in the same step (core/daemon's
// coreEffect, LEGION 2026-12-19 07:21:25Z), so none reaches the runner from it, and its words go to
// no one.
func (Core) Effect(f workflow.Effect) corerun.Effect {
	view := corerun.Effect{ID: f.ID, Kind: string(f.Kind)}
	switch f.Kind {
	case workflow.EffectOweTask, workflow.EffectOweEntry:
		view.Carry, view.Keep = true, !f.Owe.Resent
	case workflow.EffectNotice, workflow.EffectEndStep, workflow.EffectReportStep, workflow.EffectRateRetro,
		workflow.EffectJudgeClose, workflow.EffectReadMergeState, workflow.EffectAwaitChildren, workflow.EffectPost,
		workflow.EffectRoleMessage, workflow.EffectTell, workflow.EffectLateReview, workflow.EffectReadInputs, workflow.EffectJoin,
		workflow.EffectTakeMerge, workflow.EffectAwaitAgent, workflow.EffectTellCloseHolds:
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

// Answer is what the completion route answers for one apply of a report.
type Answer struct {
	// Recorded: the report was taken before, HANDOFF_ALREADY_RECORDED.
	Recorded bool
	// Refusal is the refusal the step answered, nil for none.
	Refusal *workflow.Refusal
}

// AnswerOf is the answer of result: a repeat is recorded, whatever the first apply answered, and so
// is a report the step took as one applied earlier under another key, a merger's repeat its receipt
// recovers (workflow.Recorded), which it answers with no effect and leaves unspent; otherwise the
// answer is the step's last effect where that is a refusal.
func AnswerOf(result corerun.Result[composed.WorkflowEffect]) Answer {
	if result.Repeat || !result.Spent && len(result.Effects) == 0 {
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
