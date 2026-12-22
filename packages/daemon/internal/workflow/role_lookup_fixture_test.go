package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// roleWorkerIn is RoleWorker of role on issue over the issue's open runs as tx reads them now: the
// one claim that works role's step, refused where two claims do.
func roleWorkerIn(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	runs, err := store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return "", err
	}
	return RoleWorker(project, issue.Key, role, runs)
}

// openStepNow is the run of the step key stands in at its generation, as an architect's route
// reads it with no task named (api's openStep, record.Store.OpenStep).
func openStepNow(ctx context.Context, tx pgx.Tx, records record.Store, key string) (record.StepEntry, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil {
		return record.StepEntry{}, err
	}
	if issue == nil {
		return record.StepEntry{}, fmt.Errorf("read the open step of %s: the record holds no such issue", key)
	}
	return records.OpenStep(ctx, tx, key, issue.Generation, "")
}
