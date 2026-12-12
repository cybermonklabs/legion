package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// TaskAttested exposes the production attestation predicate to tasks.sh's live proof.
func TaskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	return taskAttested(stored, task, evidence)
}

// MergeAttested is mergeAttested itself, the merge-readiness gate of the move of key's task task,
// the task that merges, into merging (transition), asked of the issue and its plan as tx holds them.
// It writes what that gate writes, finishAttested's moves of attested tasks to done and a queued
// read of the task's attestation heads, so a caller that only asks rolls tx back. It is exported for
// tasks.sh's live proof, which asks the production gate itself (joined-merge-gated,
// joined-merge-ready).
func (e *Engine) MergeAttested(ctx context.Context, tx pgx.Tx, key, task string) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if issue == nil {
		return false, fmt.Errorf("ask the merge gate of task %s of %s: the issue is not recorded", task, key)
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return false, err
	}
	s, ok := scopeOn(*issue, stored, task)
	if !ok {
		return false, fmt.Errorf("ask the merge gate of task %s of %s: its plan holds no such task", task, key)
	}
	return e.mergeAttested(ctx, tx, &s)
}
