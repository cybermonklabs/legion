package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// TaskAttested is taskAttested itself, the one attestation-validity predicate merge readiness uses:
// task of stored's run is attested where each attester that reads it, and each input such an
// attester reads beside it, holds a certificate that covers every attesting step at that input's
// passed head (attesterCovered): a pass, or a fail of another input whose work is on main (onMain
// names those; nil names none). finishAttested moves a passed task to done only on it, and
// mergeAttested, the gate of the move of a run's task that merges into merging, asks it of that
// task after asking every other task to be done. It is exported for tasks.sh's live proof, which
// asks the production predicate of a's commit directly (joined-merge-gated) and of one certificate
// in a fixture of its own (joined-post-fix-unattested).
func TaskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation, onMain map[string]bool) bool {
	return taskAttested(stored, task, evidence, onMain)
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
