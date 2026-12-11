package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// StepAuthor reads GitHub commit lists outside the workflow transaction to decide whether
// Candidate authored work judged by a testing or review step under the root's fresh-attester
// rule (R24), and applies the resulting decision as a fact. The step waits with StepWaitAuthor
// while the read is pending; the fact applies only when a fresh AuthorshipFence equals Fence, so
// a stale read can never start the author. It runs on LaneLifecycle beside TaskBranch and starts
// no agent turn.
type StepAuthor struct {
	// Generation is the issue generation of the task's plan.
	Generation uint64 `json:"generation"`
	// Task is the id of the task whose step waits for the authorship read.
	Task string `json:"task"`
	// Position is the step's place in Task (from 1).
	Position int `json:"position"`
	// Attempt is the task's join attempt (PlanTask.JoinAttempt) when the read was queued.
	Attempt int `json:"attempt"`
	// Candidate is the claim token of the agent judged for authorship.
	Candidate claim.Token `json:"candidate"`
	// Fence is the AuthorshipFence digest computed from the store when the read was queued.
	Fence string `json:"fence"`
}

func (StepAuthor) OutboxKind() OutboxKind { return OutboxKindStepAuthor }

// StepAuthorQueued says whether the outbox still holds a step_author row of issue for the same
// generation, task, position, attempt and fence, whatever its lease or its next_at.
func (s *Postgres) StepAuthorQueued(ctx context.Context, tx pgx.Tx, issue string, read StepAuthor) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'step_author'
		and (payload->>'generation')::bigint = $2 and payload->>'task' = $3
		and (payload->>'position')::int = $4 and (payload->>'attempt')::int = $5
		and payload->>'fence' = $6)`,
		issue, int64(read.Generation), read.Task, read.Position, read.Attempt, read.Fence).Scan(&queued)
	if err != nil {
		return false, fmt.Errorf("read whether the authorship read of task %s of %s is queued: %w", read.Task, issue, err)
	}
	return queued, nil
}
