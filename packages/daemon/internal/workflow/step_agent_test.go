package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A run with no plan rows starts in its worker's own claim and records it before a report.
func TestARunWithNoPlanRowsNamesNoAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	role := phase.RoleFor(issueAt(t, pool, root.Key))
	var row record.PhaseRow
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (err error) {
		row, err = engine.phaseRow(ctx, tx, issue, role)
		return err
	})
	if own := wakeTokenOf(t, root.Key, role); row.Claim != own || row.Entry != 1 || row.StepTask != "" {
		t.Fatalf("the %s's row = claim %q, entry %d, step %q; want %s, 1 and no step", role, row.Claim, row.Entry, row.StepTask, own)
	}
}
