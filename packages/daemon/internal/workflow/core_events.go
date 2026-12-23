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
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool, at time.Time) error
	Settle(ctx context.Context, tx pgx.Tx, issue, key string) error
	AgentAvailable(ctx context.Context, tx pgx.Tx, issue, key string) error
	SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, entry int64, role string) error
	Start(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
		begun record.WaitedStart) (record.StartAnswer, error)
	Delivered(ctx context.Context, tx pgx.Tx, issue string, id core.EffectID) error
	Request(ctx context.Context, tx pgx.Tx, issue, key string, r coreworkflow.Event) (intake.Result, error)
	HandBack(ctx context.Context, tx pgx.Tx, issue string) error
	Refused(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace) (bool, error)
	ShareReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, plan *record.StoredPlan, failed record.Attestation, report record.PhaseRow, text string) error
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

func pullRequestEventKey(kind string, pr record.PullRequest, at time.Time) string {
	return fmt.Sprintf("pull_request:%s:%s#%d:%s:%s", kind, pr.Repo, pr.Number, pr.HeadSHA, at.UTC().Format(time.RFC3339Nano))
}
