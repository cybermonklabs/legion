package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// CoreEvents is the workflow core's runner as the engine reaches it (internal/corerun/workflowcore's
// Events): each event of the core is applied to its issue's state in the transaction of the
// engine's fact, after the fact's own writes, so the core, not the engine, decides what it moves.
type CoreEvents interface {
	// PullRequest applies the core's pull_request event under key to issue: the pull request pr
	// names, opened, reopened, moved, merged or closed, wherever task stands, as the record holds it
	// after the handler's write; the core alone judges where it stands and whether it is the task's
	// own pull request. tells says that a head other than the commit of the implementer's held
	// completion is told to the architect. at is GitHub's clock of the fact, the event's source
	// time.
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool, at time.Time) error
	// Settle has the core settle what the fact left of issue's own objects (SettleFact): its
	// attestations, its own runs that are over, its own retro held for its children, and its own
	// carried join waits.
	Settle(ctx context.Context, tx pgx.Tx, issue, key string) error
	// AgentAvailable has the core hand on each agent the fact freed of issue (SettleFact, after the
	// starts the settle of the fact's turn made are given): the earliest start held for an agent
	// that no running step holds starts.
	AgentAvailable(ctx context.Context, tx pgx.Tx, issue, key string) error
	// SettleStart has the core end issue's own runs that are over before a start of task's step at
	// place (the engine's settleStart), the run of that place among them, in the fact's transaction.
	// entry and role are the entry and role of the run the start runs again (startAgainAt), 0 and ""
	// for a start of a new entry or none: the core keeps that run's owed task.
	SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, entry int64, role string) error
	// Start hands the core every start of task's step at place of issue the engine makes and the core
	// did not owe, busy or free, with begun, the start whole: the core decides, and
	// Start answers what it made of it. It owes the start at once where the step's agent is free,
	// holds the one wait for that agent where it is busy, or answers nothing; the engine writes no
	// wait of its own.
	Start(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
		begun record.WaitedStart) (record.StartAnswer, error)
	// Delivered tells the core, in the fact's transaction, that a writer of the fact finished unrun
	// the outbox row carrying the start effect id owed (workflow.NewDelivered): the start is no
	// longer live (OwedStartFinished).
	Delivered(ctx context.Context, tx pgx.Tx, issue string, id core.EffectID) error
	// SignOff applies the owner's sign-off of task of issue, "" where the call names none, under key
	// (the core's sign_off event): its refusal, or else the acceptance's sign-off written and the
	// task moved where the core's sign-off pass moves it, in the fact's transaction.
	SignOff(ctx context.Context, tx pgx.Tx, issue, key, task string) (*intake.Refusal, error)
	// JudgeSignOff is the core's judgement of that sign-off on the record as tx holds it, read and
	// never written: its refusal, or else the task it accepts.
	JudgeSignOff(ctx context.Context, tx pgx.Tx, issue, task string) (*intake.Refusal, string, error)
	// MergeGateJudgement loads the current task and asks the same gate as core settle.
	MergeGateJudgement(ctx context.Context, tx pgx.Tx, issue, task string) (ready, read bool, err error)
	// Request has the core judge and apply r, a request it decides on issue (a move back, a retry
	// of a step's worker, a lost worker), in the fact's transaction, under key ("" for a nonce): the
	// core's refusal is the fact's answer, a repeat of a spent key answers Duplicate and changes
	// nothing, and otherwise what it moved is carried as every core move is.
	Request(ctx context.Context, tx pgx.Tx, issue, key string, r coreworkflow.Event) (intake.Result, error)
	// Ready has the core select the tasks of issue r's trigger made ready (the core's ready event),
	// in the fact's transaction: the gate's opening, a version, the engine's own move of a task past
	// its last step, or a restart that left its task waiting for its needs. The core's carrier writes
	// each start it selects through WriteReadyStart, in its order.
	Ready(ctx context.Context, tx pgx.Tx, issue string, r coreworkflow.Ready) error
	// ReadyFirstStart has the core decide the first start r names, once its task's branch is given
	// (the core's ready_first_start event), in the fact's transaction: hold it for the issue's open
	// children, start it, or nothing where the task no longer stands as r says. stopped is the
	// place a restart's task stood at before the restart moved anything.
	ReadyFirstStart(ctx context.Context, tx pgx.Tx, issue string, r coreworkflow.ReadyFirstStart, stopped record.TaskPlace) error
	// HandBack starts again, in the fact's transaction, each start of issue's steps the engine
	// refused (refuseLostStart) that the core still owes, through StartStep with the refused start's
	// own obligation. A start whose model the deployment lists again starts once; a start whose
	// model is still unlisted stays refused without telling the controller again.
	HandBack(ctx context.Context, tx pgx.Tx, issue string) error
	// Refused says whether the start of task's step at place of issue is one the engine refused
	// (refuseLostStart) that the core still owes: no release started it.
	Refused(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace) (bool, error)
	// TaskVerifies says whether a task of issue verifies as the workflow core reads the record
	// (workflow.ATaskVerifies over the tasks its loader reads): the task the issue's verifying stands
	// over, while its close waits. While one does, a version of the issue's plan starts nothing
	// (afterVersion), and one that adds a task starts the issue's next change (versionChange).
	TaskVerifies(ctx context.Context, tx pgx.Tx, issue string) (bool, error)
	// NameVerifyingTask names the task the issue's verifying stands over
	// (record.PlanTask.VerifyingOver) where the record names none, before a version's write can move
	// the plan's sink (planGiven): the task the workflow core's loader reads as verifying, else the
	// one done task no other done task needs. It writes nothing where a task is named, outside
	// verifying, for a run with no plan rows, and where more than one task fits.
	NameVerifyingTask(ctx context.Context, tx pgx.Tx, issue string) error
	// SelectMergeEntry asks the core which sign-off and retro apply to a move or release the
	// engine already wrote at the task's merge. It removes the selected mark in tx. startsMerger
	// includes a start that waits for its agent. The caller writes that start or wait before
	// opening the returned retro; no retro is selected when its Place is zero.
	SelectMergeEntry(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, startsMerger bool) (coreworkflow.SignOffCredit, coreworkflow.RetroBesideMerge, error)
	// Entry selects the merge-forward writes of one entry, after its starts, in the fact.
	Entry(ctx context.Context, tx pgx.Tx, issue, key string, e coreworkflow.EntryApplied) error
}

// OwedStartFinished tells the workflow core that the fact finished unrun start, an outbox row that
// carried a start the core owed (record.OwedStart.OwedEffect): admission's repair of a held start
// its issue moved past, or a stop for children. The core would otherwise owe that start for good
// and answer a later start of the task at that place "already owed". A row that
// carries no owed effect tells it nothing.
func (e *Engine) OwedStartFinished(ctx context.Context, tx pgx.Tx, start record.OwedStart) error {
	if start.OwedEffect == 0 {
		return nil
	}
	return e.coreEvents.Delivered(ctx, tx, start.Issue, core.EffectID(start.OwedEffect))
}

// CoreDoor builds the engine's door to the workflow core over e, the engine New makes, and store,
// the store New was given: the daemon's runner over its pool (internal/daemon's workflowCore), or a
// test's (internal/workflow/workflowtest's Core). The core's adapter reuses e's writes, so New
// builds the door once e stands, before any fact applies.
type CoreDoor func(store record.Store, e *Engine) CoreEvents

// pullRequestEventKey is the key the pull_request event of one observation of pr is applied under:
// the kind of the fact that observed it, the pull request, its head and GitHub's clock of the fact,
// so a redelivery of the same observation applies once.
func pullRequestEventKey(kind string, pr record.PullRequest, at time.Time) string {
	return fmt.Sprintf("pull_request:%s:%s#%d:%s:%s", kind, pr.Repo, pr.Number, pr.HeadSHA, at.UTC().Format(time.RFC3339Nano))
}
