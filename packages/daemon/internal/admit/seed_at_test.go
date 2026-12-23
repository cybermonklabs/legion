package admit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/daemon/daemontest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) error {
	_, err := daemontest.SeedAt(ctx, tx, records, issue, at)
	return err
}

func seedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	return seedIssueAt(ctx, tx, records, issue, issue.Phase)
}

func replaceSeededPlan(ctx context.Context, tx pgx.Tx, records record.Store, key string, version record.PlanVersion,
	tasks []record.PlanTask, steps []record.PlanStep, at phase.Phase,
) error {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return fmt.Errorf("read %s before replacing its plan: %v (recorded %t)", key, err, issue != nil)
	}
	if err := records.DeletePlan(ctx, tx, key, version.Generation); err != nil {
		return fmt.Errorf("replace the default plan of %s: %w", key, err)
	}
	if err := recordtest.PutPlan(ctx, tx, records, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
		return fmt.Errorf("put the plan of %s: %w", key, err)
	}
	return seedIssueAt(ctx, tx, records, *issue, at)
}
