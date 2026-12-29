package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
