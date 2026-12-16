package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// CoreEvents is the workflow core's runner as the engine reaches it (internal/corerun/workflowcore's
// Events): each event of the core is applied to its issue's state in the transaction of the
// engine's fact, after the fact's own writes, so the core, not the engine, decides what it moves.
type CoreEvents interface {
	// PullRequest applies the core's pull_request event under key to issue: pr, as the handler wrote
	// it, opened, reopened or moved while task stands in implementing; own says pr is the task's own
	// pull request (ownOfTask), and tells that a head other than the commit of the implementer's held
	// completion is told to the architect.
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, own, tells bool) error
	// Settle has the core settle what the fact left of issue's own objects (SettleFact): its waits
	// for an agent the core does not hold yet, its attestations, its own runs that are over, its own
	// retro held for its children, its own carried join waits, and the agents the fact freed.
	Settle(ctx context.Context, tx pgx.Tx, issue, key string) error
	// SettleStart has the core end issue's own runs that are over before a start of task's step at
	// place (the engine's settleStart), the run of that place among them, in the fact's transaction.
	SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace) error
	// AwaitAgent hands the core the start of task's step at place of issue that the engine's start
	// found the step's agent busy for (agentBusyFor), with begun, the start whole: the core holds
	// the one wait for that agent, and the engine writes no wait of its own.
	AwaitAgent(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
		begun record.WaitedStart) error
	// HeadFailed applies the core's head_failed event under key to issue (design row 1 of
	// INFRA-3570): a check of kind ("ci" or "merge", coreflow.HeadFailedCI and HeadFailedMerge)
	// failed at head, the head of task's own pull request when the engine saw it, failing and
	// cancelled naming the checks the applied settlement holds (R7a). The core refuses a head that is
	// no longer that pull request's as stale.
	HeadFailed(ctx context.Context, tx pgx.Tx, issue, key, task, head, kind string, failing, cancelled []string) error
}

// useOwnCore gives e the door to a workflow core of its own, the one the daemon builds over its
// engine (internal/daemon's openWorkflow): the adapter over the engine's writes on its store, and a
// runner over that adapter on the engine's clock, which applies each event in the transaction of the
// engine's fact. So every engine settles its own issues through the core, whether or not a runner
// was built over it; UseCoreEvents gives it the daemon's runner instead.
func (e *Engine) useOwnCore() {
	adapter := workflowcore.New(e.store, e)
	e.coreEvents = workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(e), adapter)
}

// UseCoreEvents has the engine raise the core's events through events, the door to a runner built
// over this engine, in place of its own (useOwnCore). The runner is built over this engine, so it
// is given here, once, before any fact applies, rather than to New.
func (e *Engine) UseCoreEvents(events CoreEvents) { e.coreEvents = events }

// pullRequestEventKey is the key the pull_request event of one observation of pr is applied under:
// the kind of the fact that observed it, the pull request, its head and GitHub's clock of the fact,
// so a redelivery of the same observation applies once.
func pullRequestEventKey(kind string, pr record.PullRequest, at time.Time) string {
	return fmt.Sprintf("pull_request:%s:%s#%d:%s:%s", kind, pr.Repo, pr.Number, pr.HeadSHA, at.UTC().Format(time.RFC3339Nano))
}
