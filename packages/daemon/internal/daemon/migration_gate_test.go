package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestTheMigrationLeavesAGateThatNeverOpenedUnopened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := preReleaseStore(t)
	pool := st.Pool()
	records := record.NewStore()
	root, parked := bootProject+"-1", bootProject+"-2"
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, bootIssue(root, root, "in_progress", phase.Admitted)); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, bootIssue(parked, root, "backlog", phase.Done), phase.Done); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into design_gates (issue, artifact_id, latest_version, approved_version)
			values ($1, 'spec', 1, null)`, root); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("seed the pre-release records: %v", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the pre-release store onto the release: %v", err)
	}

	var everOpened bool
	if err := pool.QueryRow(ctx, `select ever_opened from design_gates where issue = $1`, root).Scan(&everOpened); err != nil {
		t.Fatalf("read the gate of %s: %v", root, err)
	}
	if everOpened {
		t.Fatalf("the migration marked the gate of %s as having opened, though no version of its spec was ever approved: a parked child is recorded at phase done whatever the gate did", root)
	}

	handlers := bootHandlers(t, records, 2)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot-1", intake.DaemonBooted{Boot: 1}, handlers...); err != nil {
		t.Fatalf("apply the first boot on the release: %v", err)
	}
	if holders := slotHolders(t, pool); len(holders) != 1 || holders[0] != root {
		t.Fatalf("the slots after the first boot = %v, want the root whose architect is writing the spec to keep its own", holders)
	}
}
