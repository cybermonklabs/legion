package workflow

import (
	"context"
	"fmt"
	"slices"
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
<<<<<<< HEAD
	// PullRequest applies the core's pull_request event under key to issue: the pull request pr
	// names, opened, reopened, moved, merged or closed, wherever task stands, as the record holds it
	// after the handler's write; the core alone judges where it stands and whether it is the task's
	// own pull request. tells says that a head other than the commit of the implementer's held
	// completion is told to the architect. before is the head the record held for pr before the fact
	// moved it ("" where the fact moved no head): the core's state reads pr at it, as the state stood
	// before the event, so the core sees the move. cause names the observation; use
	// the core's Cause constants where it reads the cause by name. at is the source time.
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool, before string, newWork bool, cause string, at time.Time) error
	// StuckReason is the core's reason the review round of task of issue stands stuck, as the
	// record holds it now, "" for none (workflow.StuckReason). It applies no event.
	StuckReason(ctx context.Context, tx pgx.Tx, issue, task string) (string, error)
	// RoundsWaitOnMergeState says, for each task in rounds, whether the core's review round of that
	// task of issue stands and waits on GitHub's merge state for the pull request rounds names for
	// it, the task's own or one it links, on one load of the issue's state as the record holds it now
	// (workflow.RoundWaitsOnMergeState): the waits the state's mergeWait serves. It applies no event.
	RoundsWaitOnMergeState(ctx context.Context, tx pgx.Tx, issue string, rounds map[string]record.PullRequest) (map[string]bool, error)
	// RoundReadOwed says whether the core's review round of task of issue stands on an approval of
	// pr that GitHub's next answer about its head can end, whatever merge state the record holds
	// (workflow.RoundReadOwed): the read the engine asks for the round (mergeStateOwed). It applies
	// no event.
	RoundReadOwed(ctx context.Context, tx pgx.Tx, issue, task string, pr record.PullRequest) (bool, error)
||||||| merged common ancestors
	// PullRequest applies the core's pull_request event under key to issue: the pull request pr
	// names, opened, reopened, moved, merged or closed, wherever task stands, as the record holds it
	// after the handler's write; the core alone judges where it stands and whether it is the task's
	// own pull request. tells says that a head other than the commit of the implementer's held
	// completion is told to the architect. at is GitHub's clock of the fact, the event's source
	// time.
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool, at time.Time) error
=======
	// PullRequest applies the core's pull_request event under key to issue, carrying pr as
	// the record holds it after the handler's writes. The core judges whether an implementation
	// or an existing pull request's reported review can move. tells says that a head other
	// than the commit of the implementer's held completion is told to the architect. at is
	// the event's source time, where known.
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool, at time.Time) error
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
	// Request has the core judge and apply r, a request it decides on issue (a move back, a retry
	// of a step's worker, a lost worker), in the fact's transaction, under key ("" for a nonce): the
	// core's refusal is the fact's answer, a repeat of a spent key answers Duplicate and changes
	// nothing, and otherwise what it moved is carried as every core move is.
	Request(ctx context.Context, tx pgx.Tx, issue, key string, r coreworkflow.Event) (intake.Result, error)
	// HandBack starts again, in the fact's transaction, each start of issue's steps the engine
	// refused (refuseLostStart) that the core still owes, through StartStep with the refused start's
	// own obligation. A start whose model the deployment lists again starts once; a start whose
	// model is still unlisted stays refused without telling the controller again.
	HandBack(ctx context.Context, tx pgx.Tx, issue string) error
	// Refused says whether the start of task's step at place of issue is one the engine refused
	// (refuseLostStart) that the core still owes: no release started it.
	Refused(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace) (bool, error)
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

// observeImportedPullRequest gives the core the bound pull request and the records the fact
// left, including a review decision stored on the reviewer's row. The core alone checks
// whether the report, head and decision allow the task to move.
func (e *Engine) observeImportedPullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, at time.Time) error {
	if batch, _ := ctx.Value(heldRoundsKey{}).(*heldBatch); batch != nil {
		if !slices.ContainsFunc(batch.imported, func(pending importedObservation) bool {
			return pending.scope.taskID == s.taskID
		}) {
			batch.imported = append(batch.imported, importedObservation{scope: s, at: at})
		}
		return nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || pr == nil {
		return err
	}
	source, eventID, ok := intake.FactIdentity(ctx)
	if !ok {
		return fmt.Errorf("observe the pull request of %s task %q: no intake fact identity", s.issue.Key, s.walk.Task)
	}
	key := fmt.Sprintf("pull_request:fact:%d:%q:%q:%q", s.issue.Generation, s.walk.Task, source, eventID)
	return pastTheSinksHold(e.coreEvents.PullRequest(ctx, tx, s.issue.Key, key, s.taskID.String(), *pr, false, at))
}
