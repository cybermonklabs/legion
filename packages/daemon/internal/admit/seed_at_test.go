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

// seedIssueAt seeds issue standing at at in tx, through records, as daemontest.SeedAt does: the one
// seed of an issue at a phase in this package's tests (seedPut, putIssue, seedSlottedInPhase).
func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) error {
	_, err := daemontest.SeedAt(ctx, tx, records, issue, at)
	return err
}

// seedPut is seedIssueAt at issue's own Phase, in the caller's transaction, for a seed that
// writes the issue beside other rows: a test that writes the issue's plan rows writes them first,
// so the seed places its issue in them.
func seedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	return seedIssueAt(ctx, tx, records, issue, issue.Phase)
}

// replaceSeededPlan replaces, in tx, the default plan the seed of key wrote at version's
// generation with version, tasks and steps, each task where it stands (recordtest.PutPlan) and the
// steps' agents named as a registration names them (record.NameAgents), and seeds key, as the
// record held it before the replacement, again at at on that plan (seedIssueAt).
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
