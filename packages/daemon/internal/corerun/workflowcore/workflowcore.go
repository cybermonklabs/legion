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
	// an owe_task), and starts its claim in a session of its own where fresh (the owe's Fresh). It
	// answers false where it started nothing: the deployment no longer defines the step's role or
	// model, the refusal is recorded and told, and the obligation stays open.
	StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
		from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
		fresh bool) (bool, error)
	// StartRerunStep starts role's step of task at place again in place while the task stands at its
	// merge (the core's rerun of a stale step: INFRA-3570 S3, R13, R24), the task kept where it
	// stands, told reason, naming owed with agentWaitSince as StartStep does. It answers false where
	// it started nothing, as StartStep.
	StartRerunStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, role claim.Role, reason string,
		owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time) (bool, error)
	// EnterStep moves task into place, the core's choice, whose phase is to, through the engine's own
	// move, and starts its step there with all a move into a phase starts beside it, naming owed with
	// agentWaitSince as StartStep does; the end of the run the task left stays the one the core
	// named. It answers false where the move stands but the step started nothing: the deployment no
	// longer defines its role or model.
	EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, to phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time) (bool, error)
	// TakeMergeInPlace takes the merge selected by the core without entering the merge step again.
	TakeMergeInPlace(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, merge workflow.PullRequestKey) error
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
	// into or out of a verifying, with the status of the phase it entered. taskFinished marks a
	// new pass of a task's last step, before any subsequent attestation.
	PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, taskFinished bool) error
	// BindApproval records the approval the core selected when the task moved on.
	BindApproval(ctx context.Context, tx pgx.Tx, issue record.Issue, binding workflow.ApprovalBinding) error
	// StartReady starts, as the engine's move of a task past its last step does after it, each
	// task of the issue's plan that waits and whose needs are done, task having passed its last
	// step, a step of role.
	StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error
	// RecordPass counts a move of task back from one phase to another as the engine counts one, its
	// pair among it, and fires the deployment's hooks that count it, unless its start waits; a move
	// back out of merging first ends the open retro beside the merge, as the engine's own does.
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
	// AwaitChildren holds the start of start at the place the core moved task to on the issue's wait
	// on its open children, with the task that start would have given, telling no notice.
	AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, start, from phase.Phase, handoff record.PhaseRow,
		movedBack bool, reason, cause string) error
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
		agentWaitSince time.Time) error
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
// decides what the record holds then. The owner's sign-off (sign_off) spends none either: a refused
// one leaves its fact unspent, so the fact again judges the record as it stands then, and a taken
// one is in the record (the acceptance's sign-off, and the move it made), which a sign-off again
// finds. Every other event always spends its key.
func (Core) Spent(e workflow.Event, _, next workflow.State) bool {
	switch e.Kind {
	case workflow.EventSettle, workflow.EventSettleStart, workflow.EventAgentAvailable, workflow.EventAwaitAgent, workflow.EventSignOff:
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

// Effect keeps obligation effects for composition. A refusal is only an answer (AnswerOf).
// Every other kind is carried by Carry or refused if there is no carrier for it.
// An owed task is also kept until its wait ends; a stale refusal resends an owed entry without
// opening a new wait (Owe.Resent).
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
