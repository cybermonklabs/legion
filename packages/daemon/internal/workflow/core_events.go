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

type CoreEvents interface {
	PullRequest(ctx context.Context, tx pgx.Tx, issue, key, task string, pr record.PullRequest, tells bool, at time.Time) error
	Settle(ctx context.Context, tx pgx.Tx, issue, key string) error
	AgentAvailable(ctx context.Context, tx pgx.Tx, issue, key string) error
	SettleStart(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, entry int64, role string) error
	Start(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace, movedBack bool, reason string,
		begun record.WaitedStart) (record.StartAnswer, error)
	Delivered(ctx context.Context, tx pgx.Tx, issue string, id core.EffectID) error
	SignOff(ctx context.Context, tx pgx.Tx, issue, key, task string) (*intake.Refusal, error)
	JudgeSignOff(ctx context.Context, tx pgx.Tx, issue, task string) (*intake.Refusal, string, error)
	Request(ctx context.Context, tx pgx.Tx, issue, key string, r coreworkflow.Event) (intake.Result, error)
	HandBack(ctx context.Context, tx pgx.Tx, issue string) error
	Refused(ctx context.Context, tx pgx.Tx, issue, task string, place record.TaskPlace) (bool, error)
	// Testing applies the core's testing event under key to issue (workflow.NewTesting): the core
	// decides again the move of each task of issue whose tester's report waits on the check states,
	// for cause, and for the end of a wait it asked for (workflow.CauseHeadUnread,
	// workflow.CauseWaitBound), wait names the report that wait was asked for. An issue the record
	// does not hold decides nothing.
	Testing(ctx context.Context, tx pgx.Tx, issue, key, cause string, wait record.TestingWait) error
	ShareReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, plan *record.StoredPlan, failed record.Attestation, report record.PhaseRow, text string) error
}

func (e *Engine) OwedStartFinished(ctx context.Context, tx pgx.Tx, start record.OwedStart) error {
	if start.OwedEffect == 0 {
		return nil
	}
	return e.coreEvents.Delivered(ctx, tx, start.Issue, core.EffectID(start.OwedEffect))
}

type CoreDoor func(store record.Store, e *Engine) CoreEvents

func pullRequestEventKey(kind string, pr record.PullRequest, at time.Time) string {
	return fmt.Sprintf("pull_request:%s:%s#%d:%s:%s", kind, pr.Repo, pr.Number, pr.HeadSHA, at.UTC().Format(time.RFC3339Nano))
}
